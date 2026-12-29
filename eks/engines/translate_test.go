// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/localcloud-io/localcloud-aws/eks/config"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// The specs the gateway's services make, one of each shape.
func postgresSpec() Spec {
	return Spec{
		Ref: Ref{Service: "rds", Region: "us-east-1", ID: "orders"}, Kind: Postgres, Version: "16.9",
		Username: "app", Password: "pa$$w0rd${HOME}", Database: "orders",
		Hosts: []string{"orders.c0abcdefghij.us-east-1.rds.amazonaws.com"}, Port: 5432, Nodes: 1, StorageGiB: 30,
	}
}

func mysqlSpec() Spec {
	return Spec{
		Ref: Ref{Service: "rds", Region: "eu-west-1", ID: "users"}, Kind: MySQL, Version: "8.4.5",
		Username: "admin", Password: "secret-password", Hosts: []string{"users.c0abcdefghij.eu-west-1.rds.amazonaws.com"},
		Port: 3306, Nodes: 1,
	}
}

func valkeySpec() Spec {
	return Spec{
		Ref: Ref{Service: "elasticache", Region: "us-east-1", ID: "sessions"}, Kind: Valkey, Version: "8.0",
		AuthToken: "token-with-$-sign-123", TLS: true, Nodes: 2, Port: 6379,
		Hosts: []string{
			"master.sessions.abc123.use1.cache.amazonaws.com", "replica.sessions.abc123.use1.cache.amazonaws.com",
		},
		Parameters: map[string]string{"maxmemory-policy": "allkeys-lru"},
	}
}

func redisClusterSpec() Spec {
	return Spec{
		Ref: Ref{Service: "elasticache", Region: "us-east-1", ID: "single"}, Kind: Redis, Version: "7.1",
		Nodes: 1, Port: 6379, Hosts: []string{"single.abc123.0001.use1.cache.amazonaws.com"},
	}
}

func kafkaSpec() Spec {
	return Spec{
		Ref:  Ref{Service: "kafka", Region: "us-east-1", ID: "events-6f1c2a3b-0000-4000-8000-000000000001-1"},
		Kind: Kafka, Version: "3.9.x", Nodes: 3, StorageGiB: 100, TLS: true, Plaintext: true, Port: 9092, TLSPort: 9094,
		Hosts: []string{
			"b-1.events.abc123.c2.kafka.us-east-1.amazonaws.com",
			"b-2.events.abc123.c2.kafka.us-east-1.amazonaws.com",
			"b-3.events.abc123.c2.kafka.us-east-1.amazonaws.com",
		},
		Parameters: map[string]string{"auto.create.topics.enable": "true", "num.partitions": "3"},
	}
}

func allSpecs() []Spec {
	return []Spec{postgresSpec(), mysqlSpec(), valkeySpec(), redisClusterSpec(), kafkaSpec()}
}

// The services file the specs make is pinned: it is what the stack applies.
func TestSpecsMakeTheServicesFile(t *testing.T) {
	files := map[string]*config.File{}
	for _, sp := range allSpecs() {
		f, err := entryFile(sp)
		if err != nil {
			t.Fatalf("%s: %v", sp.Ref, err)
		}
		files[sp.String()] = f
	}
	got, err := json.MarshalIndent(merge(files), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	golden := filepath.Join("testdata", "services.golden.json")
	if *update {
		if err = os.WriteFile(golden, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("the services file differs from %s (go test -run %s -update):\n%s", golden, t.Name(), got)
	}
}

// Secrets are literal: the file's ${VAR} expansion never touches them.
func TestSecretsAreLiteral(t *testing.T) {
	f, err := entryFile(postgresSpec())
	if err != nil {
		t.Fatal(err)
	}
	if got := f.RDS[0].MasterPassword; got != "pa$$w0rd${HOME}" {
		t.Errorf("password = %q", got)
	}
	f, err = entryFile(valkeySpec())
	if err != nil {
		t.Fatal(err)
	}
	if got := f.ElastiCache[0].AuthToken; got != "token-with-$-sign-123" {
		t.Errorf("token = %q", got)
	}
}

func TestSpecsTheStackRefusesAreRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Spec)
		want string
		base Spec
	}{
		"no hosts":     {base: mysqlSpec(), edit: func(s *Spec) { s.Hosts = nil }, want: "no host names"},
		"unknown kind": {base: mysqlSpec(), edit: func(s *Spec) { s.Kind = "memcached" }, want: "kind"},
		"version":      {base: postgresSpec(), edit: func(s *Spec) { s.Version = "9.6" }, want: "does not offer"},
		"brokers":      {base: kafkaSpec(), edit: func(s *Spec) { s.Nodes = 2 }, want: "3 broker names"},
		"one broker": {base: kafkaSpec(), edit: func(s *Spec) {
			s.Nodes, s.Hosts = 1, s.Hosts[:1]
		}, want: "multiple of 2 or 3"},
	} {
		t.Run(name, func(t *testing.T) {
			sp := tc.base
			tc.edit(&sp)
			if _, err := entryFile(sp); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one saying %q", err, tc.want)
			}
		})
	}
}

// One namespace holds every region's engines: the same identifier twice is
// refused rather than sharing a workload.
func TestAnIdentifierInTwoRegionsConflicts(t *testing.T) {
	a := mysqlSpec()
	b := mysqlSpec()
	b.Region = "us-west-2"
	b.Hosts = []string{"users.c0abcdefghij.us-west-2.rds.amazonaws.com"}
	fa, err := entryFile(a)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := entryFile(b)
	if err != nil {
		t.Fatal(err)
	}
	others := map[string]*config.File{a.String(): fa}
	if err := conflict(b.Ref, fb, others); !errors.Is(err, errConflict) {
		t.Errorf("err = %v, want errConflict", err)
	}
	if err := conflict(a.Ref, fa, others); err != nil {
		t.Errorf("an engine conflicts with itself: %v", err)
	}
}

func TestMSKClusterNamesFitMSKsLimit(t *testing.T) {
	long := Ref{ID: strings.Repeat("a", 64) + "-6f1c2a3b-0000-4000-8000-000000000001"}
	if n := mskClusterName(long); len(n) != 64 {
		t.Errorf("name %q is %d characters", n, len(n))
	}
	if n := mskClusterName(Ref{ID: "short"}); n != "short" {
		t.Errorf("name = %q", n)
	}
}
