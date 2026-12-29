// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// health is the gateway's GET /_localaws/health.
func health(ctx context.Context, b backend) (gateway.Health, error) {
	var h gateway.Health
	body, code, err := b.control(ctx, http.MethodGet, "/_localaws/health", nil)
	if err != nil {
		return h, err
	}
	if code != http.StatusOK {
		return h, fmt.Errorf("health check: HTTP %d", code)
	}
	if err := json.Unmarshal(body, &h); err != nil {
		return h, fmt.Errorf("health check: %w", err)
	}
	return h, nil
}

// running is the services h reports running, in the gateway's order.
func running(h gateway.Health) []string {
	var out []string
	for _, name := range gateway.Services {
		if h.Services[name] == "running" {
			out = append(out, name)
		}
	}
	return out
}

// postJSON posts v to path and turns an error answer into an error naming
// what the gateway said.
func postJSON(ctx context.Context, b backend, path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	reply, code, err := b.control(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	if code == http.StatusOK {
		return nil
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(reply, &e) == nil && e.Error != "" {
		return fmt.Errorf("awspack: %s", e.Error)
	}
	return fmt.Errorf("awspack: POST %s: HTTP %d: %s", path, code, strings.TrimSpace(string(reply)))
}
