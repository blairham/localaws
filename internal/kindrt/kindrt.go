// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kindrt runs localaws in a kind cluster: the cluster, the image
// loaded into it, and the Deployment and Service that publish the gateway on
// this machine's port, as LocalStack publishes its container's.
//
// It drives kind through kind's own library and runs kubectl inside the
// control-plane node, so it needs neither the kind nor the kubectl binary on
// this machine, and it never touches ~/.kube/config: the cluster's
// kubeconfig is written to localaws's own state directory.
package kindrt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	"sigs.k8s.io/kind/pkg/cluster"
	"sigs.k8s.io/kind/pkg/cluster/nodes"
	"sigs.k8s.io/kind/pkg/cluster/nodeutils"
	kindcmd "sigs.k8s.io/kind/pkg/cmd"
)

const (
	// DefaultCluster is the kind cluster localaws runs in.
	DefaultCluster = "localaws"
	// Namespace holds the gateway's Deployment and Service.
	Namespace = "localaws"
	// Name is the gateway's Deployment and Service.
	Name = "localaws"
	// NodePort is the Service's port on the node, which the cluster maps to
	// the host port: in the NodePort range, and fixed, because kind fixes a
	// cluster's port mappings when it creates the cluster.
	NodePort = 30566
	// podPort is the gateway's port in its pod.
	podPort = 4566
	// adminKubeconfig is the cluster admin's kubeconfig inside a kind node.
	adminKubeconfig = "/etc/kubernetes/admin.conf"
	readyTimeout    = 3 * time.Minute
)

// Options says which cluster to run in and what to run there.
type Options struct {
	Out           io.Writer
	Cluster       string
	ListenAddress string
	Image         string
	Kubeconfig    string
	Services      []string
	HostPort      int32
}

func (o *Options) defaults() {
	if o.Cluster == "" {
		o.Cluster = DefaultCluster
	}
	if o.ListenAddress == "" {
		o.ListenAddress = "127.0.0.1"
	}
	if o.HostPort == 0 {
		o.HostPort = podPort
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
}

// Runtime is localaws's kind cluster.
type Runtime struct {
	p *cluster.Provider
	o Options
}

// New returns the runtime for o. It fails when docker is not running: the
// image is loaded and the port checked through docker, so kind is held to
// its docker provider too.
func New(ctx context.Context, o Options) (*Runtime, error) {
	o.defaults()
	if err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").Run(); err != nil {
		return nil, errors.New("docker is not running: localaws runs in a kind cluster, which needs it " +
			"(or use `localaws start -runtime=process`)")
	}
	return &Runtime{
		o: o,
		p: cluster.NewProvider(cluster.ProviderWithDocker(), cluster.ProviderWithLogger(kindcmd.NewLogger())),
	}, nil
}

// Exists reports whether the cluster exists.
func (r *Runtime) Exists() (bool, error) {
	names, err := r.p.List()
	if err != nil {
		return false, err
	}
	return slices.Contains(names, r.o.Cluster), nil
}

// Up creates the cluster if it is missing, loads the image when this
// machine has it, and applies the gateway, then waits for its rollout.
func (r *Runtime) Up(ctx context.Context) error {
	exists, err := r.Exists()
	if err != nil {
		return err
	}
	if exists {
		r.progress("using kind cluster %q\n", r.o.Cluster)
	} else {
		err = r.p.Create(
			r.o.Cluster,
			cluster.CreateWithV1Alpha4Config(ClusterConfig(r.o)),
			cluster.CreateWithKubeconfigPath(r.o.Kubeconfig),
			cluster.CreateWithWaitForReady(readyTimeout),
			cluster.CreateWithDisplayUsage(false),
			cluster.CreateWithDisplaySalutation(false),
		)
		if err != nil {
			return fmt.Errorf("creating kind cluster %q: %w", r.o.Cluster, err)
		}
	}
	node, err := r.controlPlane()
	if err != nil {
		return err
	}
	err = r.checkPort(ctx, node)
	if err != nil {
		return err
	}
	imageID, err := r.loadImage(ctx)
	if err != nil {
		return err
	}
	manifest, err := Manifest(r.o, imageID)
	if err != nil {
		return err
	}
	err = r.kubectl(node, strings.NewReader(manifest), r.o.Out, "apply", "-f", "-")
	if err != nil {
		return fmt.Errorf("applying the gateway: %w", err)
	}
	return r.kubectl(node, nil, r.o.Out,
		"-n", Namespace, "rollout", "status", "deployment/"+Name, "--timeout="+readyTimeout.String())
}

// Down deletes the cluster, and every resource with it, and the kubeconfig
// written for it.
func (r *Runtime) Down() error {
	if err := r.p.Delete(r.o.Cluster, r.o.Kubeconfig); err != nil {
		return err
	}
	if r.o.Kubeconfig == "" {
		return nil
	}
	if err := os.Remove(r.o.Kubeconfig); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Logs writes the gateway's log to w, following it when follow is set.
func (r *Runtime) Logs(w io.Writer, follow bool) error {
	node, err := r.controlPlane()
	if err != nil {
		return err
	}
	args := []string{"-n", Namespace, "logs", "deployment/" + Name}
	if follow {
		args = append(args, "-f")
	}
	return r.kubectl(node, nil, w, args...)
}

// progress reports a step. It is best effort: a progress line that cannot be
// written does not fail the step it describes.
func (r *Runtime) progress(format string, a ...any) {
	if _, err := fmt.Fprintf(r.o.Out, format, a...); err != nil {
		return
	}
}

func (r *Runtime) controlPlane() (nodes.Node, error) {
	all, err := r.p.ListInternalNodes(r.o.Cluster)
	if err != nil {
		return nil, err
	}
	cps, err := nodeutils.ControlPlaneNodes(all)
	if err != nil {
		return nil, err
	}
	if len(cps) == 0 {
		return nil, fmt.Errorf("kind cluster %q has no control-plane node", r.o.Cluster)
	}
	return cps[0], nil
}

// kubectl runs kubectl as the cluster admin inside node.
func (r *Runtime) kubectl(node nodes.Node, stdin io.Reader, stdout io.Writer, args ...string) error {
	var stderr bytes.Buffer
	cmd := node.Command("kubectl", append([]string{"--kubeconfig=" + adminKubeconfig}, args...)...)
	if stdin != nil {
		cmd.SetStdin(stdin)
	}
	cmd.SetStdout(stdout).SetStderr(&stderr)
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("kubectl %s: %s", args[0], msg)
		}
		return err
	}
	return nil
}

// checkPort fails when an existing cluster does not publish NodePort on the
// host port asked for: kind fixes port mappings at creation, so the only
// remedy is a new cluster.
func (r *Runtime) checkPort(ctx context.Context, node nodes.Node) error {
	out, err := exec.CommandContext(ctx, "docker", "port", node.String(), strconv.Itoa(NodePort)+"/tcp").Output()
	if err != nil {
		return fmt.Errorf(
			"kind cluster %q does not publish port %d (was it created by localaws?); `localaws stop` deletes it",
			r.o.Cluster, NodePort,
		)
	}
	want := ":" + strconv.Itoa(int(r.o.HostPort))
	for line := range strings.Lines(string(out)) {
		if strings.HasSuffix(strings.TrimSpace(line), want) {
			return nil
		}
	}
	return fmt.Errorf("kind cluster %q publishes the gateway on %s, not port %d; `localaws stop` deletes it",
		r.o.Cluster, strings.TrimSpace(string(out)), r.o.HostPort)
}

// loadImage loads the image into every node when this machine has it, and
// returns its ID, which the pod template carries so that reloading a tag
// (localaws:dev) rolls the gateway. Without a local copy the nodes pull it,
// and the ID is empty.
func (r *Runtime) loadImage(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", r.o.Image).Output()
	if err != nil {
		r.progress("image %s is not on this machine; the cluster will pull it\n", r.o.Image)
		return "", nil //nolint:nilerr // a missing local image is not an error: the node pulls it
	}
	id := strings.TrimSpace(string(out))
	all, err := r.p.ListInternalNodes(r.o.Cluster)
	if err != nil {
		return "", err
	}
	r.progress("loading image %s into kind cluster %q\n", r.o.Image, r.o.Cluster)
	for _, n := range all {
		if got, err := nodeutils.ImageID(n, r.o.Image); err == nil && got == id {
			continue
		}
		save := exec.CommandContext(ctx, "docker", "save", r.o.Image)
		archive, err := save.StdoutPipe()
		if err != nil {
			return "", err
		}
		if err := save.Start(); err != nil {
			return "", err
		}
		loadErr := nodeutils.LoadImageArchive(n, archive)
		if err := save.Wait(); err != nil {
			return "", fmt.Errorf("docker save %s: %w", r.o.Image, err)
		}
		if loadErr != nil {
			return "", fmt.Errorf("loading %s into %s: %w", r.o.Image, n, loadErr)
		}
	}
	return id, nil
}

// ClusterConfig is the kind cluster localaws creates: one node, publishing
// NodePort on the host port.
func ClusterConfig(o Options) *v1alpha4.Cluster {
	o.defaults()
	c := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{Kind: "Cluster", APIVersion: "kind.x-k8s.io/v1alpha4"},
		Nodes: []v1alpha4.Node{{
			Role: v1alpha4.ControlPlaneRole,
			ExtraPortMappings: []v1alpha4.PortMapping{{
				ContainerPort: NodePort,
				HostPort:      o.HostPort,
				ListenAddress: o.ListenAddress,
				Protocol:      v1alpha4.PortMappingProtocolTCP,
			}},
		}},
	}
	v1alpha4.SetDefaultsCluster(c)
	return c
}

var manifestTmpl = template.Must(template.New("manifest").Parse(`apiVersion: v1
kind: Namespace
metadata:
  name: {{.Namespace}}
---
# The gateway runs Lambda functions as pods in its own namespace.
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{.Name}}
  namespace: {{.Namespace}}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: {{.Name}}-lambda
  namespace: {{.Namespace}}
rules:
- apiGroups: [""]
  resources: [pods]
  verbs: [create, get, list, delete, deletecollection]
- apiGroups: [""]
  resources: [pods/log]
  verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: {{.Name}}-lambda
  namespace: {{.Namespace}}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: {{.Name}}-lambda}
subjects: [{kind: ServiceAccount, name: {{.Name}}, namespace: {{.Namespace}}}]
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{.Name}}
  namespace: {{.Namespace}}
  labels: {app.kubernetes.io/name: {{.Name}}}
spec:
  replicas: 1
  selector:
    matchLabels: {app.kubernetes.io/name: {{.Name}}}
  template:
    metadata:
      labels: {app.kubernetes.io/name: {{.Name}}}
      annotations: {localaws/image-id: {{printf "%q" .ImageID}}}
    spec:
      serviceAccountName: {{.Name}}
      securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
      containers:
      - name: {{.Name}}
        image: {{printf "%q" .Image}}
        imagePullPolicy: IfNotPresent
        args: [{{range $i, $a := .Args}}{{if $i}}, {{end}}{{printf "%q" $a}}{{end}}]
        ports: [{name: http, containerPort: {{.PodPort}}}]
        env:
        - {name: LOCALAWS_LAMBDA_EXECUTOR, value: kube}
        - {name: LOCALAWS_IMAGE, value: {{printf "%q" .Image}}}
        - {name: LOCALAWS_LAMBDA_ENDPOINT, value: "http://{{.Name}}.{{.Namespace}}.svc.cluster.local:{{.PodPort}}"}
        - {name: POD_IP, valueFrom: {fieldRef: {fieldPath: status.podIP}}}
        - {name: POD_NAME, valueFrom: {fieldRef: {fieldPath: metadata.name}}}
        - {name: POD_UID, valueFrom: {fieldRef: {fieldPath: metadata.uid}}}
        readinessProbe:
          httpGet: {path: /_localaws/health, port: http}
          periodSeconds: 2
        securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
---
apiVersion: v1
kind: Service
metadata:
  name: {{.Name}}
  namespace: {{.Namespace}}
spec:
  type: NodePort
  selector: {app.kubernetes.io/name: {{.Name}}}
  ports: [{name: http, port: {{.PodPort}}, targetPort: http, nodePort: {{.NodePort}}}]
`))

// Manifest is the gateway's Namespace, ServiceAccount and Lambda Role,
// Deployment and Service. imageID, when
// set, is stamped on the pod template so a reloaded image rolls the pod.
func Manifest(o Options, imageID string) (string, error) {
	o.defaults()
	if o.Image == "" {
		return "", errors.New("no image to run")
	}
	args := []string{"serve", "-listen", ":" + strconv.Itoa(podPort), "-log-format", "json"}
	if len(o.Services) > 0 {
		args = append(args, "-services", strings.Join(o.Services, ","))
	}
	var b strings.Builder
	err := manifestTmpl.Execute(&b, map[string]any{
		"Namespace": Namespace, "Name": Name, "Image": o.Image, "ImageID": imageID,
		"Args": args, "PodPort": podPort, "NodePort": NodePort,
	})
	return b.String(), err
}
