// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"path/filepath"
	"strings"
	"testing"
)

// withUserConfig writes data as the user configuration in a scratch
// XDG_CONFIG_HOME, loads it, and restores the settings afterwards.
func withUserConfig(t *testing.T, data string) (userConfig, error) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if data != "" {
		write(t, filepath.Join(dir, "localaws", "config.yaml"), data)
	}
	saved := settings
	t.Cleanup(func() { settings = saved })
	c, err := loadUserConfig()
	settings = c
	return c, err
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, v := range []string{"LOCALAWS_LISTEN", "LOCALAWS_SERVICES", "LOCALAWS_ENDPOINT", "LOCALAWS_RUNTIME"} {
		t.Setenv(v, "")
	}
}

func TestNoUserConfigKeepsTheDefaults(t *testing.T) {
	clearEnv(t)
	if c, err := withUserConfig(t, ""); err != nil || c.Listen != "" || len(c.Services) != 0 {
		t.Fatalf("no file loaded %+v, %v", c, err)
	}
	var c serveConfig
	c.register(flag.NewFlagSet("t", flag.ContinueOnError))
	if c.listen != ":4566" || c.logFormat != "text" || endpoint() != "http://localhost:4566" {
		t.Errorf("listen %q, log format %q, endpoint %q", c.listen, c.logFormat, endpoint())
	}
}

func TestUserConfigSetsTheDefaults(t *testing.T) {
	clearEnv(t)
	if _, err := withUserConfig(t, "listen: 127.0.0.1:4600\nlogFormat: json\nservices: [s3, sqs]\n"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir()) // no project file
	var c serveConfig
	c.register(flag.NewFlagSet("t", flag.ContinueOnError))
	if c.listen != "127.0.0.1:4600" || c.logFormat != "json" {
		t.Errorf("listen %q, log format %q", c.listen, c.logFormat)
	}
	if got := endpoint(); got != "http://127.0.0.1:4600" {
		t.Errorf("endpoint = %q, want the configured listen address", got)
	}
	from, err := c.resolveServices()
	want, _ := userConfigPath()
	if err != nil || c.services != "s3,sqs" || from != want {
		t.Errorf("services %q from %q, %v", c.services, from, err)
	}
}

func TestFlagsEnvAndProjectWinOverTheUserConfig(t *testing.T) {
	clearEnv(t)
	if _, err := withUserConfig(t, "listen: :4600\nservices: [s3]\n"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAWS_LISTEN", ":4700")
	t.Setenv("LOCALAWS_ENDPOINT", "http://elsewhere:1")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	var c serveConfig
	c.register(fs)
	if c.listen != ":4700" || endpoint() != "http://elsewhere:1" {
		t.Errorf("environment lost to the user config: listen %q, endpoint %q", c.listen, endpoint())
	}
	if err := fs.Parse([]string{"-listen", ":4800"}); err != nil || c.listen != ":4800" {
		t.Errorf("flag lost: listen %q, %v", c.listen, err)
	}

	root := t.TempDir()
	write(t, filepath.Join(root, projectFile), "services: [dynamodb]\n")
	t.Chdir(root)
	var p serveConfig
	if from, err := p.resolveServices(); err != nil || p.services != "dynamodb" ||
		from != filepath.Join(root, projectFile) {
		t.Errorf("the project file lost to the user config: services %q from %q, %v", p.services, from, err)
	}
}

func TestUserConfigRejectsMistakes(t *testing.T) {
	for data, want := range map[string]string{
		"lisen: :4600\n":   "unknown field",
		"listen: nonsense": "listen",
	} {
		if _, err := withUserConfig(t, data); err == nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), "config.yaml") {
			t.Errorf("%q: err = %v, want one naming the file and %q", data, err, want)
		}
	}
}
