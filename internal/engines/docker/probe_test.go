// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"net"
	"strings"
	"testing"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// serveOnce answers one connection with reply after reading what the
// client sends first.
func serveOnce(t *testing.T, reply []byte, readFirst bool) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) //nolint:errcheck // a test listener
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck // a test server
		if readFirst {
			buf := make([]byte, 512)
			_, _ = conn.Read(buf) //nolint:errcheck // a test server
		}
		_, _ = conn.Write(reply) //nolint:errcheck // a test server
	}()
	return ln.Addr().String()
}

// Answers that are not the server clients get are not ready, and say why.
func TestProbeRefusals(t *testing.T) {
	msg := "SFATAL\x00Mthe database system is starting up\x00\x00"
	pgErr := append([]byte{'E', 0, 0, 0, byte(len(msg) + 4)}, msg...)
	mysqlErr := []byte{9, 0, 0, 0, 0xff, 0x10, 0x04, 'b', 'u', 's', 'y', '!', '!'}
	for name, tc := range map[string]struct {
		want  string
		reply []byte
		spec  engines.Spec
		read  bool
	}{
		"postgres starting": {
			spec: engines.Spec{Kind: engines.Postgres, Username: "u"}, want: "starting up", reply: pgErr, read: true,
		},
		"mysql error": {spec: engines.Spec{Kind: engines.MySQL}, want: "busy", reply: mysqlErr},
		"redis loading": {
			spec: engines.Spec{Kind: engines.Redis}, want: "LOADING",
			reply: []byte("-LOADING loading the dataset\r\n"), read: true,
		},
		"redis bad auth": {
			spec: engines.Spec{Kind: engines.Valkey, AuthToken: "t"}, want: "AUTH", reply: []byte("-WRONGPASS\r\n"), read: true,
		},
		"kafka short": {
			spec: engines.Spec{Kind: engines.Kafka, Nodes: 3}, want: "1 of 3 brokers", reply: kafkaReply(1), read: true,
		},
	} {
		err := probe(t.Context(), tc.spec, serveOnce(t, tc.reply, tc.read))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if err := probe(
		t.Context(),
		engines.Spec{Kind: engines.Kafka, Nodes: 2},
		serveOnce(t, kafkaReply(2), true),
	); err != nil {
		t.Errorf("kafka of two brokers: %v", err)
	}
}

func kafkaReply(brokers byte) []byte {
	// size 12: correlation 0x10ca1, throttle 0, brokers.
	return []byte{0, 0, 0, 12, 0, 1, 0x0c, 0xa1, 0, 0, 0, 0, 0, 0, 0, brokers}
}
