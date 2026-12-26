// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lambda

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blairham/localaws/internal/awsproto"
)

const (
	serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	podTaskRoot       = "/var/task"
	podRuntimeDir     = "/var/runtime"
	runtimeContainer  = "runtime"
	codeContainer     = "code"
	codePath          = "/localaws/code"
	// podStartTimeout bounds scheduling, the image pulls and the code fetch:
	// the runtime image is pulled before, by Prepare.
	podStartTimeout = 5 * time.Minute
	// pullTimeout bounds pulling a runtime image (about 140 MB).
	pullTimeout = 15 * time.Minute
	// logQuiet is how long a pod's log stream must be idle before an
	// invocation's logs are taken: the stream lags the runtime a little.
	logQuiet         = 50 * time.Millisecond
	logLagMax        = 300 * time.Millisecond
	labelOwner       = "localaws/executor"
	pullIfNotPresent = "IfNotPresent"
	gracePeriod      = "gracePeriodSeconds"
	taskVolume       = "task"
	dnsAlphabet      = "abcdefghijklmnopqrstuvwxyz0123456789"
)

// runtimeImages are the AWS Lambda base images a function's pod runs.
var runtimeImages = map[string]string{
	"nodejs18.x":      "public.ecr.aws/lambda/nodejs:18",
	"nodejs20.x":      "public.ecr.aws/lambda/nodejs:20",
	"nodejs22.x":      "public.ecr.aws/lambda/nodejs:22",
	"python3.9":       "public.ecr.aws/lambda/python:3.9",
	"python3.10":      "public.ecr.aws/lambda/python:3.10",
	"python3.11":      "public.ecr.aws/lambda/python:3.11",
	"python3.12":      "public.ecr.aws/lambda/python:3.12",
	"python3.13":      "public.ecr.aws/lambda/python:3.13",
	"provided":        "public.ecr.aws/lambda/provided:al2",
	"provided.al2":    "public.ecr.aws/lambda/provided:al2",
	"provided.al2023": "public.ecr.aws/lambda/provided:al2023",
}

// KubeConfig is where a KubeExecutor runs function pods.
type KubeConfig struct {
	// Image is localaws's own image: a pod's init container runs it to
	// fetch the function's code.
	Image string
	// Endpoint is localaws as pods reach it, for AWS_ENDPOINT_URL.
	Endpoint string
	// PodIP, PodName and PodUID are the gateway's pod: runtimes reach the
	// Runtime API at its IP, and it owns function pods, so the cluster
	// removes them if the gateway goes away without stopping them.
	PodIP, PodName, PodUID string
	Namespace              string
	// API is the Kubernetes API server's URL.
	API string
	// TokenFile holds the service account token; it is read for every
	// request, since the kubelet rotates it.
	TokenFile string
	Client    *http.Client
}

// KubeConfigFromEnv is the KubeConfig of a gateway running in a pod: the
// service account the pod mounts, and the LOCALAWS_* variables and pod
// fields the kind runtime's manifest sets.
func KubeConfigFromEnv() (KubeConfig, error) {
	c := KubeConfig{
		Image:     os.Getenv("LOCALAWS_IMAGE"),
		Endpoint:  os.Getenv("LOCALAWS_LAMBDA_ENDPOINT"),
		PodIP:     os.Getenv("POD_IP"),
		PodName:   os.Getenv("POD_NAME"),
		PodUID:    os.Getenv("POD_UID"),
		TokenFile: filepath.Join(serviceAccountDir, "token"),
	}
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return c, errors.New(
			"the kube Lambda executor runs in a Kubernetes pod, and this is not one (KUBERNETES_SERVICE_HOST is unset)",
		)
	}
	c.API = "https://" + net.JoinHostPort(host, port)
	for name, v := range map[string]string{
		"LOCALAWS_IMAGE": c.Image, "LOCALAWS_LAMBDA_ENDPOINT": c.Endpoint,
		"POD_IP": c.PodIP, "POD_NAME": c.PodName, "POD_UID": c.PodUID,
	} {
		if v == "" {
			return c, fmt.Errorf("the kube Lambda executor needs %s", name)
		}
	}
	ns, err := os.ReadFile(filepath.Join(serviceAccountDir, "namespace"))
	if err != nil {
		return c, fmt.Errorf("reading the pod's namespace: %w", err)
	}
	c.Namespace = strings.TrimSpace(string(ns))
	ca, err := os.ReadFile(filepath.Join(serviceAccountDir, "ca.crt"))
	if err != nil {
		return c, fmt.Errorf("reading the cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return c, errors.New("the cluster CA has no certificates")
	}
	c.Client = &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	return c, nil
}

// KubeExecutor runs each execution environment as a pod: the AWS Lambda
// base image for the runtime, with the code fetched into /var/task by an
// init container. It talks to the Kubernetes API over plain HTTP, so the
// server keeps no Kubernetes dependency.
type KubeExecutor struct {
	c  KubeConfig
	id string // labels this executor's pods, so Close removes only them

	mu    sync.Mutex
	pulls map[string]*pull // by image
}

// pull is one image pull, shared by everyone who needs that image.
type pull struct {
	done chan struct{}
	err  error
}

// NewKubeExecutor returns an executor that runs functions as pods.
func NewKubeExecutor(c KubeConfig) *KubeExecutor {
	if c.Client == nil {
		c.Client = http.DefaultClient
	}
	return &KubeExecutor{c: c, id: awsproto.RandomString(10, dnsAlphabet), pulls: map[string]*pull{}}
}

// Listen listens on every interface: runtimes reach it from their pods
// at the gateway pod's IP.
func (x *KubeExecutor) Listen() (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", ":0")
	if err != nil {
		return nil, err
	}
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close() //nolint:errcheck // the address error is the one to report
		return nil, fmt.Errorf("listener address %v is not TCP", ln.Addr())
	}
	port := tcp.Port
	return &advertised{Listener: ln, addr: advertisedAddr(net.JoinHostPort(x.c.PodIP, strconv.Itoa(port)))}, nil
}

// advertised is a listener whose address is the one clients dial.
type advertised struct {
	net.Listener
	addr net.Addr
}

func (l *advertised) Addr() net.Addr { return l.addr }

type advertisedAddr string

func (a advertisedAddr) Network() string { return "tcp" }
func (a advertisedAddr) String() string  { return string(a) }

// Close removes every pod this executor started.
func (x *KubeExecutor) Close() error {
	q := url.Values{"labelSelector": {labelOwner + "=" + x.id}, gracePeriod: {"0"}}
	err := x.call(context.Background(), http.MethodDelete, x.podsPath("")+"?"+q.Encode(), nil, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

// Start creates the pod and waits until its runtime is running.
func (x *KubeExecutor) Start(spec Spec, out io.Writer) (Process, error) {
	image, ok := runtimeImages[spec.Runtime]
	if !ok {
		return nil, &startError{fmt.Errorf("runtime %s has no base image", spec.Runtime)}
	}
	if x.c.Endpoint != "" {
		spec.Endpoint = x.c.Endpoint
	}
	// Normally done when the function was created; this waits for a pull
	// still running, or retries one that failed.
	if err := x.Prepare(context.Background(), spec.Runtime); err != nil {
		return nil, err
	}
	pod := x.functionPod(spec, image)
	name := pod.Metadata.Name
	ctx := context.Background()
	if err := x.call(ctx, http.MethodPost, x.podsPath(""), pod, nil); err != nil {
		return nil, fmt.Errorf("creating the pod for %s: %w", spec.Function, err)
	}
	p := &podProcess{x: x, name: name, out: out, done: make(chan struct{})}
	if err := x.waitRunning(ctx, name); err != nil {
		p.Kill()
		return nil, err
	}
	go p.follow()
	return p, nil
}

func (x *KubeExecutor) podsPath(name string) string {
	p := "/api/v1/namespaces/" + url.PathEscape(x.c.Namespace) + "/pods"
	if name != "" {
		p += "/" + url.PathEscape(name)
	}
	return p
}

var notDNS = regexp.MustCompile(`[^a-z0-9-]+`)

// podName is a pod name for an environment of fn: DNS-safe, unique.
func podName(fn string) string {
	n := strings.Trim(notDNS.ReplaceAllString(strings.ToLower(fn), "-"), "-")
	if len(n) > 40 {
		n = strings.TrimRight(n[:40], "-")
	}
	if n == "" {
		n = "fn"
	}
	return "lambda-" + n + "-" + awsproto.RandomString(6, dnsAlphabet)
}

// ---- the pod ----

// pod is the part of a Kubernetes Pod localaws writes.
type pod struct {
	APIVersion string  `json:"apiVersion"`
	Kind       string  `json:"kind"`
	Metadata   podMeta `json:"metadata"`
	Spec       podBody `json:"spec"`
}

type podMeta struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace"`
	Labels          map[string]string `json:"labels"`
	OwnerReferences []ownerRef        `json:"ownerReferences,omitempty"`
}

type ownerRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
}

type podBody struct {
	RestartPolicy                 string      `json:"restartPolicy"`
	AutomountServiceAccountToken  bool        `json:"automountServiceAccountToken"`
	EnableServiceLinks            bool        `json:"enableServiceLinks"`
	TerminationGracePeriodSeconds int         `json:"terminationGracePeriodSeconds"`
	InitContainers                []container `json:"initContainers,omitempty"`
	Containers                    []container `json:"containers"`
	Volumes                       []volume    `json:"volumes,omitempty"`
}

type container struct {
	Name            string           `json:"name"`
	Image           string           `json:"image"`
	ImagePullPolicy string           `json:"imagePullPolicy"`
	Command         []string         `json:"command,omitempty"`
	Args            []string         `json:"args,omitempty"`
	WorkingDir      string           `json:"workingDir,omitempty"`
	Env             []envVar         `json:"env,omitempty"`
	VolumeMounts    []volumeMount    `json:"volumeMounts,omitempty"`
	Resources       *resources       `json:"resources,omitempty"`
	SecurityContext *securityContext `json:"securityContext"`
}

type envVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type volumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

type resources struct {
	Limits map[string]string `json:"limits"`
}

type securityContext struct {
	AllowPrivilegeEscalation bool         `json:"allowPrivilegeEscalation"`
	Capabilities             capabilities `json:"capabilities"`
	ReadOnlyRootFilesystem   bool         `json:"readOnlyRootFilesystem,omitempty"`
}

type capabilities struct {
	Drop []string `json:"drop"`
}

type volume struct {
	Name     string   `json:"name"`
	EmptyDir struct{} `json:"emptyDir"`
}

// locked is the security context of every container localaws starts.
func locked(readOnlyRoot bool) *securityContext {
	return &securityContext{Capabilities: capabilities{Drop: []string{"ALL"}}, ReadOnlyRootFilesystem: readOnlyRoot}
}

// newPod is a pod of this executor's, owned by the gateway's pod.
func (x *KubeExecutor) newPod(name, component string, labels map[string]string) *pod {
	p := &pod{APIVersion: "v1", Kind: "Pod", Metadata: podMeta{Name: name, Namespace: x.c.Namespace}}
	p.Metadata.Labels = map[string]string{
		"app.kubernetes.io/managed-by": "localaws", "app.kubernetes.io/component": component, labelOwner: x.id,
	}
	for k, v := range labels {
		p.Metadata.Labels[k] = v
	}
	if x.c.PodName != "" && x.c.PodUID != "" {
		p.Metadata.OwnerReferences = []ownerRef{{APIVersion: "v1", Kind: "Pod", Name: x.c.PodName, UID: x.c.PodUID}}
	}
	p.Spec = podBody{RestartPolicy: "Never"}
	return p
}

// functionPod is an execution environment's pod.
func (x *KubeExecutor) functionPod(spec Spec, image string) *pod {
	p := x.newPod(podName(spec.Function), "lambda", map[string]string{
		"localaws/function": strings.Trim(notDNS.ReplaceAllString(strings.ToLower(spec.Function), "-"), "-"),
	})
	vars := lambdaEnv(spec, podTaskRoot, podRuntimeDir)
	env := make([]envVar, 0, len(vars))
	for _, e := range vars {
		k, v, _ := strings.Cut(e, "=")
		env = append(env, envVar{Name: k, Value: v})
	}
	runtime := container{
		Name: runtimeContainer, Image: image, ImagePullPolicy: pullIfNotPresent, WorkingDir: podTaskRoot, Env: env,
		VolumeMounts: []volumeMount{
			{Name: taskVolume, MountPath: podTaskRoot, ReadOnly: true},
			{Name: "tmp", MountPath: "/tmp"},
		},
		Resources:       &resources{Limits: map[string]string{"memory": strconv.Itoa(spec.Memory) + "Mi"}},
		SecurityContext: locked(true),
	}
	if strings.HasPrefix(spec.Runtime, "provided") {
		// A custom runtime is the package's bootstrap, run directly.
		runtime.Command = []string{podTaskRoot + "/bootstrap"}
	} else {
		// The base image's entrypoint takes the handler and, with
		// AWS_LAMBDA_RUNTIME_API set, runs the runtime against it.
		runtime.Args = []string{spec.Handler}
	}
	p.Spec.InitContainers = []container{{
		Name: codeContainer, Image: x.c.Image, ImagePullPolicy: pullIfNotPresent,
		Args:            []string{"lambda-fetch-code", "http://" + spec.API + codePath, podTaskRoot},
		VolumeMounts:    []volumeMount{{Name: taskVolume, MountPath: podTaskRoot}},
		SecurityContext: locked(false),
	}}
	p.Spec.Containers = []container{runtime}
	p.Spec.Volumes = []volume{{Name: taskVolume}, {Name: "tmp"}}
	return p
}

// ---- waiting for the pod ----

type containerState struct {
	Name  string `json:"name"`
	State struct {
		Waiting *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting"`
		Running    *struct{} `json:"running"`
		Terminated *struct {
			ExitCode int    `json:"exitCode"`
			Reason   string `json:"reason"`
			Message  string `json:"message"`
		} `json:"terminated"`
	} `json:"state"`
}

type podStatus struct {
	Status struct {
		Phase                 string           `json:"phase"`
		Message               string           `json:"message"`
		InitContainerStatuses []containerState `json:"initContainerStatuses"`
		ContainerStatuses     []containerState `json:"containerStatuses"`
	} `json:"status"`
}

// fatalWaits are container waiting reasons that will not clear up.
var fatalWaits = map[string]bool{
	"InvalidImageName": true, "ErrImageNeverPull": true, "CreateContainerConfigError": true, "CreateContainerError": true,
}

// waiting is why a container is not running yet, unless that is just
// the normal course of starting.
func waiting(c containerState) string {
	w := c.State.Waiting
	if w == nil || w.Reason == "" || w.Reason == "ContainerCreating" || w.Reason == "PodInitializing" {
		return ""
	}
	return w.Reason + ": " + w.Message
}

func (x *KubeExecutor) waitRunning(ctx context.Context, name string) error {
	deadline := time.Now().Add(podStartTimeout)
	var last string
	for {
		var st podStatus
		if err := x.call(ctx, http.MethodGet, x.podsPath(name), nil, &st); err != nil {
			return fmt.Errorf("watching pod %s: %w", name, err)
		}
		running, why, err := x.podProgress(ctx, name, &st)
		if running || err != nil {
			return err
		}
		if why != "" {
			last = why
		}
		if time.Now().After(deadline) {
			if last == "" {
				last = "still " + strings.ToLower(st.Status.Phase)
			}
			return fmt.Errorf("pod %s did not start within %s (%s)", name, podStartTimeout, last)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// podProgress reads a function pod's status: whether its runtime runs,
// why it does not yet, or why it never will.
func (x *KubeExecutor) podProgress(ctx context.Context, name string, st *podStatus) (bool, string, error) {
	var why string
	for _, c := range st.Status.InitContainerStatuses {
		if t := c.State.Terminated; t != nil && t.ExitCode != 0 {
			return false, "", fmt.Errorf("fetching the function's code in pod %s failed: %s",
				name, x.containerLog(ctx, name, codeContainer))
		}
		if w := waiting(c); w != "" {
			why = w
		}
	}
	for _, c := range st.Status.ContainerStatuses {
		if c.Name != runtimeContainer {
			continue
		}
		if c.State.Running != nil {
			return true, "", nil
		}
		if t := c.State.Terminated; t != nil {
			return false, "", fmt.Errorf("the runtime in pod %s exited at once (%s, exit code %d): %s",
				name, t.Reason, t.ExitCode, x.containerLog(ctx, name, runtimeContainer))
		}
		if w := waiting(c); w != "" {
			if fatalWaits[c.State.Waiting.Reason] {
				return false, "", fmt.Errorf("pod %s cannot start: %s", name, w)
			}
			why = w
		}
	}
	if st.Status.Phase == "Failed" || st.Status.Phase == "Succeeded" {
		return false, "", fmt.Errorf("pod %s ended before its runtime ran: %s %s", name, st.Status.Phase, st.Status.Message)
	}
	return false, why, nil
}

// containerLog is the end of a container's log, to explain a failure.
func (x *KubeExecutor) containerLog(ctx context.Context, pod, container string) string {
	q := url.Values{"container": {container}, "tailLines": {"20"}}
	req, err := x.request(ctx, http.MethodGet, x.podsPath(pod)+"/log?"+q.Encode(), nil)
	if err != nil {
		return err.Error()
	}
	resp, err := x.c.Client.Do(req)
	if err != nil {
		return err.Error()
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(b))
}

// ---- a running pod ----

type podProcess struct {
	x    *KubeExecutor
	name string
	out  io.Writer
	done chan struct{}

	mu      sync.Mutex
	lastLog time.Time
	err     error
}

// follow copies the runtime's log to out until the container stops, then
// records how it ended.
func (p *podProcess) follow() {
	defer close(p.done)
	ctx := context.Background()
	q := url.Values{"container": {runtimeContainer}, "follow": {"true"}}
	req, err := p.x.request(ctx, http.MethodGet, p.x.podsPath(p.name)+"/log?"+q.Encode(), nil)
	if err == nil {
		var resp *http.Response
		if resp, err = p.x.c.Client.Do(req); err == nil {
			_, err = io.Copy(stampWriter{p}, resp.Body)
			_ = resp.Body.Close() //nolint:errcheck // read-only
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = p.exitStatus(ctx, err)
}

// exitStatus is how the runtime ended, once its log stream has.
func (p *podProcess) exitStatus(ctx context.Context, streamErr error) error {
	for range 40 {
		var st podStatus
		err := p.x.call(ctx, http.MethodGet, p.x.podsPath(p.name), nil, &st)
		if errors.Is(err, errNotFound) {
			return errors.New("signal: killed")
		}
		for _, c := range st.Status.ContainerStatuses {
			if t := c.State.Terminated; c.Name == runtimeContainer && t != nil {
				if t.ExitCode == 0 {
					return nil
				}
				return fmt.Errorf("exit status %d", t.ExitCode)
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	if streamErr != nil {
		return streamErr
	}
	return errors.New("the runtime's log ended while it still ran")
}

type stampWriter struct{ p *podProcess }

func (w stampWriter) Write(b []byte) (int, error) {
	w.p.mu.Lock()
	w.p.lastLog = time.Now()
	w.p.mu.Unlock()
	return w.p.out.Write(b)
}

func (p *podProcess) Wait() error {
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func (p *podProcess) Kill() { p.x.deletePod(context.Background(), p.name) }

// deletePod removes a pod at once; one already gone is fine.
func (x *KubeExecutor) deletePod(ctx context.Context, name string) {
	q := url.Values{gracePeriod: {"0"}}
	err := x.call(ctx, http.MethodDelete, x.podsPath(name)+"?"+q.Encode(), nil, nil)
	if err != nil && !errors.Is(err, errNotFound) {
		slog.Default().Warn("lambda: deleting a function pod", "pod", name, "error", err)
	}
}

// settleLogs waits until the log stream has caught up with the runtime:
// idle for logQuiet, or logLagMax at most.
func (p *podProcess) settleLogs() {
	start := time.Now()
	for time.Since(start) < logLagMax {
		p.mu.Lock()
		quiet := time.Since(p.lastLog) >= logQuiet
		p.mu.Unlock()
		if quiet {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---- the API ----

var errNotFound = errors.New("not found")

func (x *KubeExecutor) request(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, x.c.API+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if x.c.TokenFile != "" {
		tok, err := os.ReadFile(x.c.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("reading the service account token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	return req, nil
}

func (x *KubeExecutor) call(ctx context.Context, method, path string, body, out any) error {
	req, err := x.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	resp, err := x.c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode >= 300 {
		var st struct{ Message string }
		if json.Unmarshal(b, &st) == nil && st.Message != "" {
			return fmt.Errorf("kubernetes %s %s: %s", method, path, st.Message)
		}
		return fmt.Errorf("kubernetes %s %s: %s", method, path, resp.Status)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// ---- the init container's side ----

// FetchCode downloads a function's package from its environment's Runtime
// API endpoint and unpacks it into dir: what a function pod's init
// container runs (`localaws lambda-fetch-code`).
func FetchCode(ctx context.Context, src, dir string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetching %s: %s", src, resp.Status)
	}
	code, err := io.ReadAll(io.LimitReader(resp.Body, maxZipSize+1))
	if err != nil {
		return err
	}
	if err := unzip(code, dir); err != nil {
		return err
	}
	// Zip tools often drop the execute bit, and a custom runtime's
	// bootstrap must have it; the runtime container mounts dir read-only.
	boot := filepath.Join(dir, "bootstrap")
	if _, err := os.Stat(boot); err == nil {
		return os.Chmod(boot, 0o755) //nolint:gosec // an executable, run by another user
	}
	return nil
}

// Prepare pulls a runtime's base image onto the node, once: a pod that
// runs the image and exits. Functions on that runtime are Pending until
// it is done, as Lambda's are while it readies them.
func (x *KubeExecutor) Prepare(ctx context.Context, runtime string) error {
	image, ok := runtimeImages[runtime]
	if !ok {
		return fmt.Errorf("runtime %s has no base image", runtime)
	}
	x.mu.Lock()
	p := x.pulls[image]
	if p == nil {
		p = &pull{done: make(chan struct{})}
		x.pulls[image] = p
		// Shared by every caller, so no one caller's cancellation stops it.
		go x.pull(context.WithoutCancel(ctx), image, p)
	}
	x.mu.Unlock()
	select {
	case <-p.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if p.err != nil {
		x.mu.Lock()
		if x.pulls[image] == p {
			delete(x.pulls, image) // the next Prepare tries again
		}
		x.mu.Unlock()
	}
	return p.err
}

func (x *KubeExecutor) pull(ctx context.Context, image string, p *pull) {
	defer close(p.done)
	pod := x.newPod("lambda-pull-"+awsproto.RandomString(8, dnsAlphabet), "lambda-pull", nil)
	pod.Spec.Containers = []container{{
		Name: "pull", Image: image, ImagePullPolicy: pullIfNotPresent,
		Command: []string{"sh", "-c", "exit 0"}, SecurityContext: locked(false),
	}}
	if err := x.call(ctx, http.MethodPost, x.podsPath(""), pod, nil); err != nil {
		p.err = fmt.Errorf("pulling %s: %w", image, err)
		return
	}
	defer x.deletePod(ctx, pod.Metadata.Name)
	deadline := time.Now().Add(pullTimeout)
	var last string
	for time.Now().Before(deadline) {
		var st podStatus
		if err := x.call(ctx, http.MethodGet, x.podsPath(pod.Metadata.Name), nil, &st); err != nil {
			p.err = fmt.Errorf("pulling %s: %w", image, err)
			return
		}
		for _, c := range st.Status.ContainerStatuses {
			switch {
			case c.State.Running != nil || c.State.Terminated != nil:
				return // the image is on the node
			case c.State.Waiting != nil && c.State.Waiting.Reason != "ContainerCreating":
				last = c.State.Waiting.Reason + ": " + c.State.Waiting.Message
				if fatalWaits[c.State.Waiting.Reason] {
					p.err = fmt.Errorf("pulling %s: %s", image, last)
					return
				}
			}
		}
		time.Sleep(time.Second)
	}
	if last == "" {
		last = "no progress"
	}
	p.err = fmt.Errorf("pulling %s did not finish within %s (%s)", image, pullTimeout, last)
}
