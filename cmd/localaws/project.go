// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// projectFile is the per-project configuration localaws start reads,
// found by walking up from the working directory, as .tool-versions is.
const projectFile = ".localaws.yaml"

// stateRunning is how /_localaws/services reports a running service.
const stateRunning = "running"

// project is what a .localaws.yaml may say.
type project struct {
	// Services are the services this project needs; localaws runs only
	// these unless -services or LOCALAWS_SERVICES says otherwise.
	Services []string `json:"services"`
}

// findProject returns the nearest .localaws.yaml at or above dir, and its
// path; no file is no project, not an error.
func findProject(dir string) (*project, string, error) {
	for {
		path := filepath.Join(dir, projectFile)
		data, err := os.ReadFile(path) //nolint:gosec // the path is built from the working directory, not input
		switch {
		case err == nil:
			var p project
			if yerr := yaml.UnmarshalStrict(data, &p); yerr != nil {
				return nil, path, fmt.Errorf("%s: %w", path, yerr)
			}
			return &p, path, nil
		case !errors.Is(err, fs.ErrNotExist):
			return nil, path, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, "", nil
		}
		dir = parent
	}
}

// resolveServices fills in c.services from the project file when neither
// -services nor LOCALAWS_SERVICES chose them, and says where they came from.
func (c *serveConfig) resolveServices() (string, error) {
	if c.services != "" {
		return "", nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	p, path, err := findProject(wd)
	if err != nil {
		return "", err
	}
	if p == nil {
		if len(settings.Services) == 0 {
			return "", nil
		}
		c.services = strings.Join(settings.Services, ",")
		return userConfigPath()
	}
	if len(p.Services) == 0 {
		return "", fmt.Errorf("%s lists no services; list some, or delete it to run them all", path)
	}
	c.services = strings.Join(p.Services, ",")
	return path, nil
}

// runChange is localaws enable and localaws disable: it changes the running
// services without a restart. A disabled service's state is discarded.
func runChange(verb string, names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("usage: localaws %s <service>... (see `localaws services`)", verb)
	}
	var change gateway.ServiceChange
	if verb == "enable" {
		change.Enable = names
	} else {
		change.Disable = names
	}
	body, err := json.Marshal(change)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint()+"/_localaws/services", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("localaws is not reachable at %s: %w", endpoint(), err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response body
	var out struct {
		Services map[string]string `json:"services"`
		Error    string            `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("unexpected answer from %s: %w", endpoint(), err)
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New(out.Error)
	}
	var running []string
	for s, state := range out.Services {
		if state == stateRunning {
			running = append(running, s)
		}
	}
	sort.Strings(running)
	fmt.Printf("running: %s\n", strings.Join(running, ", "))
	return nil
}
