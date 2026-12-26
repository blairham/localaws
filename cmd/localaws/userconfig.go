// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"
)

// userConfig is $XDG_CONFIG_HOME/localaws/config.yaml (default
// ~/.config/localaws/config.yaml): this user's defaults, for every
// project. Each setting gives way to its flag and its environment
// variable, and services also to a project's .localaws.yaml.
type userConfig struct {
	Listen    string   `json:"listen"`
	Runtime   string   `json:"runtime"`
	LogFormat string   `json:"logFormat"`
	Image     string   `json:"image"`
	Cluster   string   `json:"cluster"`
	Services  []string `json:"services"`
}

// settings is the loaded user configuration; the zero value, no file,
// leaves every built-in default alone.
var settings userConfig

// userConfigPath is where the user configuration lives.
func userConfigPath() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "localaws", "config.yaml"), nil
}

// loadUserConfig reads the user configuration; no file is no settings,
// not an error, and an unknown key is an error, so a typo is not silently
// ignored.
func loadUserConfig() (userConfig, error) {
	var c userConfig
	path, err := userConfigPath()
	if err != nil {
		return c, nil //nolint:nilerr // no home directory, so no user configuration
	}
	data, err := os.ReadFile(path) //nolint:gosec // the path is the user's own config directory
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return c, nil
	case err != nil:
		return c, err
	}
	if err := yaml.UnmarshalStrict(data, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.Listen != "" {
		if _, _, _, err := listenURL(c.Listen); err != nil {
			return c, fmt.Errorf("%s: listen: %w", path, err)
		}
	}
	return c, nil
}

// or is s, or def when s is empty.
func or(s, def string) string {
	if s != "" {
		return s
	}
	return def
}
