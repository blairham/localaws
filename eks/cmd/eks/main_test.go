// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/localcloud-io/localcloud-aws/eks/internal/lb"
	"github.com/localcloud-io/localcloud-aws/eks/podidentity"
)

// The arguments existing clusters' manifests and containers give the image
// (stack's Deployments and DaemonSet, podidentity's init container,
// lifecycle's load balancer controller and lb's proxies) still parse.
func TestTheArgumentsClustersGiveStillParse(t *testing.T) {
	w, err := parseWebhook(io.Discard, []string{
		"-config-secret=kind-aws/pod-identity", "-tls-dir=/tls", "-listen=:8443", "-trust-image=img:1",
	})
	if err != nil || w != (webhookOptions{"kind-aws/pod-identity", "/tls", ":8443", "img:1"}) {
		t.Errorf("webhook: %+v, %v", w, err)
	}
	a, err := parseAgent(io.Discard, []string{"-config-secret=kind-aws/pod-identity", "-credential-lifetime=5m"})
	if err != nil || a != (agentOptions{"kind-aws/pod-identity", 5 * time.Minute}) {
		t.Errorf("agent: %+v, %v", a, err)
	}
	l, err := parseLBController(io.Discard, []string{
		"-cluster=c", "-image=img:1", "-address=127.0.0.1", "-class=a", "-class=b", "-default",
	})
	if err != nil || l.Cluster != "c" || l.Image != "img:1" || l.Network != "kind" ||
		l.Socket != "/var/run/docker.sock" || !reflect.DeepEqual([]string(l.Classes), []string{"a", "b"}) || !l.Default {
		t.Errorf("lb-controller: %+v, %v", l, err)
	}
	p, err := parseProxy(
		io.Discard,
		[]string{"-id=c/ns/svc", "-map=80=c-control-plane:30080", "-map=443=c-control-plane:30443"},
	)
	if err != nil || p.ID != "c/ns/svc" || len(p.Maps) != 2 {
		t.Errorf("proxy: %+v, %v", p, err)
	}
	if want, _ := lb.ParseMapping("80=c-control-plane:30080"); len(p.Maps) > 0 && p.Maps[0] != want {
		t.Errorf("proxy's first mapping: %+v, want %+v", p.Maps[0], want)
	}
	b, err := parseALB(io.Discard, []string{
		"-namespace=kind-aws", "-service=alb", "-class=kind-aws", "-address=127.0.0.1", "-health=:10254",
		"-issuer=kind-aws-ca", "-host-port=8081=80",
	})
	if err != nil || b.Namespace != "kind-aws" || b.Service != "alb" || b.Class != "kind-aws" ||
		b.Issuer != "kind-aws-ca" || !reflect.DeepEqual(b.HostPorts, map[int32]int32{8081: 80}) || albAddress(b) != "127.0.0.1" {
		t.Errorf("alb: %+v, %v", b, err)
	}
	b, err = parseALB(io.Discard, []string{"-namespace=kind-aws", "-service=alb", "-service-address"})
	if err != nil || albAddress(b) != "" {
		t.Errorf("alb -service-address: %+v (address %q), %v", b, albAddress(b), err)
	}
	c, err := parseCABundle(io.Discard, []string{"-out=" + podidentity.TrustDir})
	if err != nil || c.Out != podidentity.TrustDir || c.System != "/etc/ssl/certs/ca-certificates.crt" {
		t.Errorf("ca-bundle: %+v, %v", c, err)
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	for name, args := range map[string][]string{
		"no process":        nil,
		"unknown process":   {"create"},
		"missing required":  {"webhook", "-tls-dir=/tls"},
		"unknown flag":      {"agent", "-config-secret=a/b", "-nope"},
		"bad config secret": {"agent", "-config-secret=nobody"},
		"bad host port":     {"alb", "-namespace=n", "-service=s", "-host-port=80"},
		"bad mapping":       {"proxy", "-map=nonsense"},
		"stray argument":    {"ca-bundle", "-out=/x", "extra"},
	} {
		var stderr strings.Builder
		if code := run(args, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want 2 (%s)", name, code, stderr.String())
		}
	}
}

func TestCABundleWritesTheBundle(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "system.crt")
	if err := os.WriteFile(system, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(podidentity.CAEnv, testCA(t))
	var stderr strings.Builder
	if code := run([]string{"ca-bundle", "-out=" + dir, "-system=" + system}, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, podidentity.TrustBundleFile)); err != nil {
		t.Errorf("no bundle written: %v", err)
	}
}

// testCA is a self-signed CA certificate, PEM-encoded.
func testCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestStringsFlagRepeats(t *testing.T) {
	var s stringsFlag
	for _, v := range []string{"a", "b"} {
		if err := s.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if s.String() != "a,b" {
		t.Errorf("%q", s.String())
	}
	if err := parse(flags("x", io.Discard), []string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: %v", err)
	}
}
