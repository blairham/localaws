// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awsproto

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestReadBodyDecodesAWSChunked(t *testing.T) {
	for name, tc := range map[string]struct {
		sha, body string
	}{
		"signed chunks": {
			"STREAMING-AWS4-HMAC-SHA256-PAYLOAD",
			"5;chunk-signature=abc\r\nhello\r\n6;chunk-signature=def\r\n world\r\n0;chunk-signature=000\r\n\r\n",
		},
		"unsigned with trailing checksum": {
			"STREAMING-UNSIGNED-PAYLOAD-TRAILER",
			"b\r\nhello world\r\n0\r\nx-amz-checksum-crc32:DUoRhQ==\r\n\r\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPut, "http://localhost/b/k", strings.NewReader(tc.body))
			r.Header.Set("X-Amz-Content-Sha256", tc.sha)
			got, err := ReadBody(r)
			if err != nil || string(got) != "hello world" {
				t.Fatalf("ReadBody = %q, %v", got, err)
			}
		})
	}
	r, _ := http.NewRequest(http.MethodPut, "http://localhost/b/k", io.NopCloser(strings.NewReader("5\r\nhel")))
	r.Header.Set("Content-Encoding", "aws-chunked")
	if _, err := ReadBody(r); err == nil {
		t.Fatal("a truncated chunk was accepted")
	}
}

func TestRegionAndService(t *testing.T) {
	r, _ := http.NewRequest(http.MethodPost, "http://localhost/", nil)
	r.Header.Set(
		"Authorization",
		"AWS4-HMAC-SHA256 Credential=test/20261225/eu-west-1/sqs/aws4_request, SignedHeaders=host, Signature=x",
	)
	if Region(r) != "eu-west-1" || SigningService(r) != "sqs" || AccessKey(r) != "test" {
		t.Fatalf("region %q service %q key %q", Region(r), SigningService(r), AccessKey(r))
	}
	if Region(httpRequest()) != DefaultRegion {
		t.Fatal("unsigned request should be in the default region")
	}
}

func httpRequest() *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "http://localhost/", nil)
	return r
}
