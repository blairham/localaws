// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kindrt

import (
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// docs parses a multi-document manifest into one map per document.
func docs(t *testing.T, manifest string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for doc := range strings.SplitSeq(manifest, "\n---\n") {
		var m map[string]any
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("manifest document does not parse: %v\n%s", err, doc)
		}
		out = append(out, m)
	}
	return out
}

func dig(m any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			mm, _ := m.(map[string]any)
			m = mm[k]
		case int:
			s, _ := m.([]any)
			if k >= len(s) {
				return nil
			}
			m = s[k]
		}
	}
	return m
}

func TestManifest(t *testing.T) {
	got, err := Manifest(Options{Image: "localaws:dev", Services: []string{"s3", "sqs"}}, "sha256:abc")
	if err != nil {
		t.Fatal(err)
	}
	d := docs(t, got)
	if len(d) != 3 {
		t.Fatalf("want Namespace, Deployment, Service; got %d documents", len(d))
	}
	for i, kind := range []string{"Namespace", "Deployment", "Service"} {
		if d[i]["kind"] != kind {
			t.Errorf("document %d is %v, want %s", i, d[i]["kind"], kind)
		}
	}
	ctr := dig(d[1], "spec", "template", "spec", "containers", 0)
	if img := dig(ctr, "image"); img != "localaws:dev" {
		t.Errorf("image = %v", img)
	}
	wantArgs := []any{"serve", "-listen", ":4566", "-log-format", "json", "-services", "s3,sqs"}
	if args := dig(ctr, "args"); !reflect.DeepEqual(args, wantArgs) {
		t.Errorf("args = %v, want %v", args, wantArgs)
	}
	if id := dig(d[1], "spec", "template", "metadata", "annotations", "localaws/image-id"); id != "sha256:abc" {
		t.Errorf("image-id annotation = %v", id)
	}
	if np := dig(d[2], "spec", "ports", 0, "nodePort"); np != float64(NodePort) {
		t.Errorf("nodePort = %v, want %d", np, NodePort)
	}
}

func TestManifestAllServices(t *testing.T) {
	got, err := Manifest(Options{Image: "localaws:dev"}, "")
	if err != nil {
		t.Fatal(err)
	}
	args := dig(docs(t, got)[1], "spec", "template", "spec", "containers", 0, "args")
	if s, _ := args.([]any); len(s) != 5 {
		t.Errorf("args = %v: no -services when all run", args)
	}
}

func TestManifestNeedsImage(t *testing.T) {
	if _, err := Manifest(Options{}, ""); err == nil {
		t.Fatal("want an error without an image")
	}
}

func TestClusterConfig(t *testing.T) {
	c := ClusterConfig(Options{HostPort: 14566})
	if len(c.Nodes) != 1 || len(c.Nodes[0].ExtraPortMappings) != 1 {
		t.Fatalf("want one node with one port mapping, got %+v", c.Nodes)
	}
	pm := c.Nodes[0].ExtraPortMappings[0]
	if pm.ContainerPort != NodePort || pm.HostPort != 14566 || pm.ListenAddress != "127.0.0.1" {
		t.Errorf("port mapping = %+v", pm)
	}
}
