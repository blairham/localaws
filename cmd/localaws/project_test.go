// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProjectFileIsFoundAboveTheWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, projectFile), "services: [s3, sqs]\n")
	deep := filepath.Join(root, "services", "api", "internal")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)
	t.Setenv("LOCALAWS_SERVICES", "")

	var c serveConfig
	from, err := c.resolveServices()
	if err != nil {
		t.Fatal(err)
	}
	if c.services != "s3,sqs" || from != filepath.Join(root, projectFile) {
		t.Fatalf("services %q from %q", c.services, from)
	}
	if got, err := c.enabled(); err != nil || strings.Join(got, ",") != "s3,sqs" {
		t.Fatalf("enabled = %v, %v", got, err)
	}
}

func TestExplicitServicesWinOverTheProjectFile(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, projectFile), "services: [s3]\n")
	t.Chdir(root)
	c := serveConfig{services: "dynamodb"} // from -services or LOCALAWS_SERVICES
	from, err := c.resolveServices()
	if err != nil || from != "" || c.services != "dynamodb" {
		t.Fatalf("services %q from %q, %v", c.services, from, err)
	}
}

func TestNoProjectFileMeansEveryService(t *testing.T) {
	t.Chdir(t.TempDir())
	var c serveConfig
	if from, err := c.resolveServices(); err != nil || from != "" || c.services != "" {
		t.Fatalf("services %q from %q, %v", c.services, from, err)
	}
	if got, err := c.enabled(); err != nil || got != nil {
		t.Fatalf("enabled = %v, %v; want nil (all)", got, err)
	}
}

func TestBadProjectFiles(t *testing.T) {
	cases := map[string]string{
		"services: [s3, nope]\n": `unknown service "nope"`,
		"service: [s3]\n":        "unknown field", // a typo in the key is not silently ignored
		"services: []\n":         "lists no services",
		"services: s3\n":         "cannot unmarshal",
	}
	for data, want := range cases {
		root := t.TempDir()
		write(t, filepath.Join(root, projectFile), data)
		t.Chdir(root)
		var c serveConfig
		_, err := c.resolveServices()
		if err == nil {
			_, err = c.enabled()
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want one containing %q", data, err, want)
		}
	}
}
