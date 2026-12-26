// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"reflect"
	"testing"
)

func TestListenURL(t *testing.T) {
	for _, tc := range []struct {
		listen, base, host string
		port               uint16
	}{
		{":4566", "http://127.0.0.1:4566", "127.0.0.1", 4566},
		{"0.0.0.0:4567", "http://127.0.0.1:4567", "127.0.0.1", 4567},
		{"[::]:4568", "http://127.0.0.1:4568", "127.0.0.1", 4568},
		{"192.168.1.5:80", "http://192.168.1.5:80", "192.168.1.5", 80},
	} {
		base, host, port, err := listenURL(tc.listen)
		if err != nil || base != tc.base || host != tc.host || port != tc.port {
			t.Errorf("listenURL(%q) = %q, %q, %d, %v; want %q, %q, %d",
				tc.listen, base, host, port, err, tc.base, tc.host, tc.port)
		}
	}
	for _, bad := range []string{"4566", ":0", ":http", ":70000"} {
		if _, _, _, err := listenURL(bad); err == nil {
			t.Errorf("listenURL(%q): want an error", bad)
		}
	}
}

func TestServeConfigEnabled(t *testing.T) {
	got, err := (&serveConfig{services: "s3, sqs"}).enabled()
	if err != nil || !reflect.DeepEqual(got, []string{"s3", "sqs"}) {
		t.Errorf("enabled = %v, %v", got, err)
	}
	if got, err := (&serveConfig{}).enabled(); err != nil || got != nil {
		t.Errorf("no -services: enabled = %v, %v; want all (nil)", got, err)
	}
	if _, err := (&serveConfig{services: "s3,glacier"}).enabled(); err == nil {
		t.Error("an unknown service: want an error")
	}
}
