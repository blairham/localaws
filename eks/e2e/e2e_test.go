// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package e2e installs the eks module's add-ons on real clusters (plain kind
// and k3s). It skips unless LOCALCLOUD_EKS_E2E=1: it needs docker, kind, the
// eks image (make image-eks) and minutes, and makes and deletes clusters.
//
// Every command runs with HOME, KUBECONFIG and XDG_STATE_HOME in a temporary
// directory, so nothing here reads or writes the user's own files.
package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/localcloud-io/localcloud-aws/eks/internal/lifecycle"
)

// image is the eks image the tests load into their clusters: make image-eks
// builds it.
const image = lifecycle.DevImage

// env is one test's isolated environment.
type env struct {
	dir  string
	vars []string
}

func setup(t *testing.T) *env {
	t.Helper()
	if os.Getenv("LOCALCLOUD_EKS_E2E") != "1" {
		t.Skip("set LOCALCLOUD_EKS_E2E=1 to run against real clusters")
	}
	dir := t.TempDir()
	vars := os.Environ()
	// docker finds its context under DOCKER_CONFIG, else ~/.docker: keep
	// pointing it at the real one, read-only, when HOME moves.
	if os.Getenv("DOCKER_CONFIG") == "" {
		if home, herr := os.UserHomeDir(); herr == nil {
			vars = append(vars, "DOCKER_CONFIG="+filepath.Join(home, ".docker"))
		}
	}
	vars = append(vars,
		"HOME="+dir,
		"KUBECONFIG="+filepath.Join(dir, "kubeconfig"),
		"XDG_STATE_HOME="+filepath.Join(dir, "state"),
		"NO_COLOR=1",
	)
	return &env{dir: dir, vars: vars}
}

// run runs a program in the environment, logging its output and returning
// its exit code.
func (e *env) run(t *testing.T, timeout time.Duration, name string, args ...string) int {
	t.Helper()
	// Not t.Context(): cleanups run commands too, after it is canceled.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = e.vars
	cmd.Dir = e.dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	t.Logf("$ %s %s\n%s%s", filepath.Base(name), strings.Join(args, " "), out.String(), errOut.String())
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	t.Fatalf("%s: %v", name, err)
	return -1
}

func client(t *testing.T, kubeconfig, kubeContext string) *kubernetes.Clientset {
	t.Helper()
	rules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		rules, &clientcmd.ConfigOverrides{CurrentContext: kubeContext},
	).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

// dumpOnFailure logs every pod that is not ready, with its containers'
// states and the end of their logs, and the cluster's warnings, so a failed
// run says why.
func dumpOnFailure(t *testing.T, cs *kubernetes.Clientset) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		pods, err := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Logf("listing pods: %v", err)
			return
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.Status.Phase == corev1.PodSucceeded || podReady(p) {
				continue
			}
			t.Logf("pod %s/%s: %s %s", p.Namespace, p.Name, p.Status.Phase, p.Status.Message)
			for _, c := range p.Status.ContainerStatuses {
				t.Logf("  container %s: ready=%t restarts=%d state=%+v last=%+v",
					c.Name, c.Ready, c.RestartCount, c.State, c.LastTerminationState)
				for _, previous := range []bool{false, true} {
					tail := int64(20)
					b, lerr := cs.CoreV1().Pods(p.Namespace).GetLogs(p.Name, &corev1.PodLogOptions{
						Container: c.Name, Previous: previous, TailLines: &tail,
					}).DoRaw(ctx)
					if lerr == nil && len(b) > 0 {
						t.Logf("  %s's log (previous=%t):\n%s", c.Name, previous, b)
					}
				}
			}
		}
		events, err := cs.CoreV1().Events("").List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"})
		if err != nil {
			t.Logf("listing events: %v", err)
			return
		}
		for _, ev := range events.Items {
			t.Logf("warning %s/%s %s: %s", ev.InvolvedObject.Namespace, ev.InvolvedObject.Name, ev.Reason, ev.Message)
		}
	})
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
