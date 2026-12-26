// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestASecondBackgroundInstanceIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), pidFile)
	// This test's own process stands in for a running instance.
	if err := writePidFile(path, os.Getpid(), "http://127.0.0.1:4566"); err != nil {
		t.Fatal(err)
	}
	err := checkNoBackground(path)
	if err == nil || !strings.Contains(err.Error(), "already running") ||
		!strings.Contains(err.Error(), "http://127.0.0.1:4566") {
		t.Fatalf("err = %v", err)
	}
	pid, base, err := readPidFile(path)
	if err != nil || pid != os.Getpid() || base != "http://127.0.0.1:4566" {
		t.Fatalf("read back %d %q %v", pid, base, err)
	}
}

func TestStalePidFilesDoNotBlockAStart(t *testing.T) {
	dir := t.TempDir()
	done := exec.Command("true")
	if err := done.Run(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"dead":    "", // filled in below
		"garbage": "not a pid\n",
		"zero":    "0\n",
	}
	if err := writePidFile(filepath.Join(dir, "dead"), done.Process.Pid, "http://x"); err != nil {
		t.Fatal(err)
	}
	for name, data := range cases {
		path := filepath.Join(dir, name)
		if data != "" {
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := checkNoBackground(path); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := checkNoBackground(filepath.Join(dir, "missing")); err != nil {
		t.Errorf("no pid file: %v", err)
	}
}

func TestOldPidFilesStillStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), pidFile)
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil { // the format before the URL was recorded
		t.Fatal(err)
	}
	if pid, base, err := readPidFile(path); err != nil || pid != 12345 || base != "" {
		t.Fatalf("read %d %q %v", pid, base, err)
	}
}
