// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// probeTimeout bounds one node's readiness probe.
const probeTimeout = 3 * time.Second

// probe reports whether the engine node at addr serves clients: a TCP
// connection and the start of its protocol. Postgres answers a startup
// message with an authentication request, MySQL greets with a protocol 10
// handshake, Redis OSS and Valkey answer PING (after AUTH), and a Kafka
// broker answers a Metadata request listing every broker of its cluster.
// While a database image initializes it serves only its local socket, so a
// TCP answer is the server clients will get.
func probe(ctx context.Context, spec engines.Spec, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close() //nolint:errcheck // a probe
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl) //nolint:errcheck // reads then fail with a timeout
	}
	switch spec.Kind {
	case engines.Postgres:
		return probePostgres(conn, spec.Username)
	case engines.MySQL:
		return probeMySQL(conn)
	case engines.Redis, engines.Valkey:
		return probeRedis(conn, spec.AuthToken)
	case engines.Kafka:
		return probeKafka(conn, nodeCount(spec))
	}
	return nil
}

func probePostgres(conn net.Conn, user string) error {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, int32(196608)) //nolint:errcheck // a bytes.Buffer
	for _, s := range []string{"user", user, "database", postgres} {
		body.WriteString(s)
		body.WriteByte(0)
	}
	body.WriteByte(0)
	msg := binary.BigEndian.AppendUint32(nil, uint32(body.Len()+4)) //nolint:gosec // a few bytes
	if _, err := conn.Write(append(msg, body.Bytes()...)); err != nil {
		return err
	}
	var head [5]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	switch head[0] {
	case 'R':
		return nil
	case 'E':
		n := min(int(binary.BigEndian.Uint32(head[1:]))-4, 4096)
		rest := make([]byte, max(n, 0))
		_, _ = io.ReadFull(conn, rest) //nolint:errcheck // the message is a courtesy
		return fmt.Errorf("postgres: %s", pgError(rest))
	}
	return fmt.Errorf("postgres: unexpected message %q", head[0])
}

// pgError is an ErrorResponse's message field.
func pgError(b []byte) string {
	for f := range bytes.SplitSeq(b, []byte{0}) {
		if len(f) > 1 && f[0] == 'M' {
			return string(f[1:])
		}
	}
	return "an error"
}

func probeMySQL(conn net.Conn) error {
	var head [4]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return fmt.Errorf("mysql: %w", err)
	}
	n := int(head[0]) | int(head[1])<<8 | int(head[2])<<16
	if n < 1 || n > 1<<16 {
		return fmt.Errorf("mysql: a greeting of %d bytes", n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return fmt.Errorf("mysql: %w", err)
	}
	switch payload[0] {
	case 10:
		return nil
	case 0xff:
		if len(payload) > 3 {
			return fmt.Errorf("mysql: %s", payload[3:])
		}
	}
	return fmt.Errorf("mysql: unexpected greeting 0x%02x", payload[0])
}

func probeRedis(conn net.Conn, token string) error {
	r := bufio.NewReader(conn)
	if token != "" {
		if _, err := fmt.Fprintf(conn, "*2\r\n$4\r\nAUTH\r\n$%d\r\n%s\r\n", len(token), token); err != nil {
			return err
		}
		if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, "+OK") {
			return fmt.Errorf("AUTH: %q %w", strings.TrimSpace(line), err)
		}
	}
	if _, err := io.WriteString(conn, "*1\r\n$4\r\nPING\r\n"); err != nil {
		return err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return fmt.Errorf("PING: %w", err)
	}
	if !strings.HasPrefix(line, "+PONG") {
		return fmt.Errorf("PING: %s", strings.TrimSpace(line))
	}
	return nil
}

// kafkaMetadataVersion is the Metadata request version the probe sends:
// the oldest every supported Kafka (3.8 to 4.x) serves.
const kafkaMetadataVersion = 4

func probeKafka(conn net.Conn, brokers int) error {
	const correlation = 0x10ca1
	var req bytes.Buffer
	w := func(v any) { _ = binary.Write(&req, binary.BigEndian, v) } //nolint:errcheck // a bytes.Buffer
	w(int16(3))                                                      // Metadata
	w(int16(kafkaMetadataVersion))                                   //
	w(int32(correlation))
	w(int16(len("localaws")))
	req.WriteString("localaws")
	w(int32(-1))                                                 // every topic
	w(int8(0))                                                   // allow_auto_topic_creation
	msg := binary.BigEndian.AppendUint32(nil, uint32(req.Len())) //nolint:gosec // a few bytes
	if _, err := conn.Write(append(msg, req.Bytes()...)); err != nil {
		return err
	}
	var size int32
	if err := binary.Read(conn, binary.BigEndian, &size); err != nil {
		return fmt.Errorf("kafka: %w", err)
	}
	if size < 12 || size > 16<<20 {
		return fmt.Errorf("kafka: a response of %d bytes", size)
	}
	resp := make([]byte, size)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return fmt.Errorf("kafka: %w", err)
	}
	if binary.BigEndian.Uint32(resp) != correlation {
		return errors.New("kafka: the response is not to the probe")
	}
	// correlation id, throttle time, then the brokers array's length.
	n := int(int32(binary.BigEndian.Uint32(resp[8:]))) //nolint:gosec // a signed wire field
	if n < brokers {
		return fmt.Errorf("kafka: %d of %d brokers in the cluster", n, brokers)
	}
	return nil
}
