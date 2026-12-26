// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kindrt

import (
	"encoding/json"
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
	kinds := []string{"Namespace", "ServiceAccount", "Role", "RoleBinding", "Deployment", "Service"}
	if len(d) != len(kinds) {
		t.Fatalf("want %v; got %d documents", kinds, len(d))
	}
	for i, kind := range kinds {
		if d[i]["kind"] != kind {
			t.Errorf("document %d is %v, want %s", i, d[i]["kind"], kind)
		}
	}
	ctr := dig(d[4], "spec", "template", "spec", "containers", 0)
	if img := dig(ctr, "image"); img != "localaws:dev" {
		t.Errorf("image = %v", img)
	}
	wantArgs := []any{"serve", "-listen", ":4566", "-log-format", "json", "-services", "s3,sqs"}
	if args := dig(ctr, "args"); !reflect.DeepEqual(args, wantArgs) {
		t.Errorf("args = %v, want %v", args, wantArgs)
	}
	if sa := dig(d[4], "spec", "template", "spec", "serviceAccountName"); sa != Name {
		t.Errorf("serviceAccountName = %v, want %s", sa, Name)
	}
	var spec struct {
		Env []struct {
			ValueFrom any `json:"valueFrom"`
			Name      string
			Value     string
		}
	}
	raw, err := json.Marshal(ctr)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	env := map[string]any{}
	for _, e := range spec.Env {
		env[e.Name] = e.Value
		if e.ValueFrom != nil {
			env[e.Name] = "fieldRef"
		}
	}
	for k, v := range map[string]any{
		"LOCALAWS_LAMBDA_EXECUTOR": "kube", "LOCALAWS_IMAGE": "localaws:dev",
		"LOCALAWS_LAMBDA_ENDPOINT": "http://localaws.localaws.svc.cluster.local:4566",
		"POD_IP":                   "fieldRef", "POD_NAME": "fieldRef", "POD_UID": "fieldRef",
	} {
		if env[k] != v {
			t.Errorf("env %s = %v, want %v", k, env[k], v)
		}
	}
	if verbs := dig(
		d[2],
		"rules",
		0,
		"verbs",
	); !reflect.DeepEqual(
		verbs,
		[]any{"create", "get", "list", "delete", "deletecollection"},
	) {
		t.Errorf("Role verbs = %v", verbs)
	}
	if id := dig(d[4], "spec", "template", "metadata", "annotations", "localaws/image-id"); id != "sha256:abc" {
		t.Errorf("image-id annotation = %v", id)
	}
	if np := dig(d[5], "spec", "ports", 0, "nodePort"); np != float64(NodePort) {
		t.Errorf("nodePort = %v, want %d", np, NodePort)
	}
}

func TestManifestAllServices(t *testing.T) {
	got, err := Manifest(Options{Image: "localaws:dev"}, "")
	if err != nil {
		t.Fatal(err)
	}
	args := dig(docs(t, got)[4], "spec", "template", "spec", "containers", 0, "args")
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
