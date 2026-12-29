// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

func newDriver(t *testing.T, f *fakeDaemon) *Driver {
	t.Helper()
	d, err := New(t.Context(), Config{Socket: f.socket, Owner: "test-owner"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Shutdown(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return d
}

// waitFor polls Status until the engine is in state, and returns its
// endpoint then.
func waitFor(t *testing.T, d *Driver, ref engines.Ref, state engines.State) engines.Endpoint {
	t.Helper()
	var st engines.Status
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		ep, s, err := d.Status(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		if st = s; st.State == state {
			return ep
		}
	}
	t.Fatalf("%s: state %+v, want %s", ref, st, state)
	return engines.Endpoint{}
}

// portOf is a TCP listener's port.
func portOf(t *testing.T, ln net.Listener) int {
	t.Helper()
	a, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("not a TCP listener: %v", ln.Addr())
	}
	return a.Port
}

func env(c *fakeContainer, name string) string {
	for _, e := range c.env {
		if v, ok := strings.CutPrefix(e, name+"="); ok {
			return v
		}
	}
	return ""
}

// A cache of a primary and a replica: two containers of the pinned image
// on the driver's network, the replica following the primary by name, each
// published on 127.0.0.1; creating until both answer PING after AUTH; then
// deleted with its volumes, and Close removes the network.
func TestCacheLifecycle(t *testing.T) {
	f := newFakeDaemon(t)
	d := newDriver(t, f)
	ref := engines.Ref{Service: "elasticache", Region: "us-east-1", ID: "sessions"}
	spec := engines.Spec{
		Ref: ref, Kind: engines.Valkey, Version: "8.0", Nodes: 2, AuthToken: "a-token-of-sixteen-chars",
		Hosts: []string{"master.sessions.example", "replica.sessions.example"}, Port: 6379,
	}
	_, st, err := d.Ensure(t.Context(), spec)
	if err != nil || st.State != engines.Creating {
		t.Fatalf("Ensure = %+v, %v", st, err)
	}
	ep := waitFor(t, d, ref, engines.Available)

	cs := f.byRef(ref.String())
	if len(cs) != 2 {
		t.Fatalf("%d containers", len(cs))
	}
	slices.SortFunc(cs, func(a, b *fakeContainer) int { return strings.Compare(a.name, b.name) })
	primary, replica := cs[0], cs[1]
	if primary.image != "valkey/valkey:8.0.14" || !slices.Contains(f.pulls, "valkey/valkey:8.0.14") {
		t.Errorf("image %q, pulls %v", primary.image, f.pulls)
	}
	if primary.labels[labelOwner] != "test-owner" || primary.labels[labelManaged] != "localcloud" {
		t.Errorf("labels %v", primary.labels)
	}
	if !slices.Contains(primary.cmd, "--requirepass") || slices.Contains(primary.cmd, "--replicaof") {
		t.Errorf("primary cmd %q", primary.cmd)
	}
	if i := slices.Index(replica.cmd, "--replicaof"); i < 0 || replica.cmd[i+1] != primary.name {
		t.Errorf("replica cmd %q", replica.cmd)
	}
	if primary.network != d.network || f.networks[d.network][labelOwner] != "test-owner" {
		t.Errorf("network %q, networks %v", primary.network, f.networks)
	}
	if len(ep.Addresses) != 2 || ep.Addresses[0].Host != "127.0.0.1" ||
		strconv.Itoa(int(ep.Addresses[0].Port)) != primary.hostPort ||
		strconv.Itoa(int(ep.Addresses[1].Port)) != replica.hostPort {
		t.Errorf("endpoint %+v, ports %s %s", ep, primary.hostPort, replica.hostPort)
	}
	if len(f.volumes) != 2 {
		t.Errorf("volumes %v", f.volumes)
	}

	// The same spec again changes nothing.
	creates := f.creates
	if _, st, err := d.Ensure(t.Context(), spec); err != nil || st.State != engines.Available || f.creates != creates {
		t.Errorf("Ensure again = %+v, %v; %d creates", st, err, f.creates-creates)
	}

	if err := d.Delete(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, d, ref, engines.Gone)
	if n := len(f.byRef(ref.String())); n != 0 || len(f.volumes) != 0 {
		t.Errorf("after Delete: %d containers, volumes %v", n, f.volumes)
	}
	if err := d.Delete(t.Context(), ref); err != nil {
		t.Errorf("deleting a gone engine: %v", err)
	}
	if err := d.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.networks) != 0 {
		t.Errorf("Close left networks %v", f.networks)
	}
}

// A cache cluster's one node is both its addresses' node.
func TestCacheOneNode(t *testing.T) {
	f := newFakeDaemon(t)
	d := newDriver(t, f)
	ref := engines.Ref{Service: "elasticache", Region: "us-east-1", ID: "c1"}
	if _, _, err := d.Ensure(t.Context(), engines.Spec{
		Ref: ref, Kind: engines.Redis, Version: "4.0.10", Hosts: []string{"a", "b"},
	}); err != nil {
		t.Fatal(err)
	}
	ep := waitFor(t, d, ref, engines.Available)
	if len(ep.Addresses) != 2 || ep.Addresses[0] != ep.Addresses[1] {
		t.Errorf("endpoint %+v", ep)
	}
	if cs := f.byRef(ref.String()); len(cs) != 1 || cs[0].image != "redis:4.0.14" || cs[0].cmd[0] != "redis-server" {
		t.Errorf("containers %+v", cs)
	}
}

// A Postgres instance: the image pinned for its major, the master user in
// the environment; a new password is set in the running engine, not by
// making it again.
func TestPostgres(t *testing.T) {
	f := newFakeDaemon(t)
	d := newDriver(t, f)
	ref := engines.Ref{Service: "rds", Region: "us-east-1", ID: "db1"}
	spec := engines.Spec{
		Ref: ref, Kind: engines.Postgres, Version: "16.9", Username: "admin", Password: "secret-1",
		Database: "app", Hosts: []string{"db1.example"}, Port: 5432, Nodes: 1,
	}
	if _, _, err := d.Ensure(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	ep := waitFor(t, d, ref, engines.Available)
	cs := f.byRef(ref.String())
	if len(cs) != 1 || cs[0].image != "postgres:16.16" || env(cs[0], "POSTGRES_USER") != "admin" ||
		env(cs[0], "POSTGRES_PASSWORD") != "secret-1" || env(cs[0], "POSTGRES_DB") != "app" {
		t.Fatalf("container %+v", cs[0])
	}
	if len(ep.Addresses) != 1 || strconv.Itoa(int(ep.Addresses[0].Port)) != cs[0].hostPort {
		t.Errorf("endpoint %+v", ep)
	}

	id := cs[0].id
	spec.Password = "secret-2"
	if _, st, err := d.Ensure(t.Context(), spec); err != nil || st.State != engines.Modifying {
		t.Fatalf("Ensure = %+v, %v", st, err)
	}
	waitFor(t, d, ref, engines.Available)
	if again := f.byRef(ref.String()); len(again) != 1 || again[0].id != id {
		t.Errorf("a new password made the engine again")
	}
	if len(f.execs) != 1 || f.execs[0][0] != "psql" || !strings.Contains(strings.Join(f.execs[0], " "), "'secret-2'") {
		t.Errorf("execs %q", f.execs)
	}

	// Another major is refused; a parameter makes the node again.
	spec.Version = "17.5"
	if _, _, err := d.Ensure(t.Context(), spec); !errors.Is(err, engines.ErrUnsupported) {
		t.Errorf("a major upgrade = %v", err)
	}
	spec.Version = "16.9"
	spec.Parameters = map[string]string{"work_mem": "8MB", "rds.force_ssl": "0"}
	if _, _, err := d.Ensure(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	waitFor(t, d, ref, engines.Available)
	cs = f.byRef(ref.String())
	if len(cs) != 1 || cs[0].id == id || strings.Join(cs[0].cmd, " ") != "postgres -c work_mem=8MB" {
		t.Errorf("after a parameter: %+v", cs)
	}

	// A reboot is Restarting, then Available.
	if err := d.Restart(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, d, ref, engines.Available)
}

// MySQL's master user is made with every privilege by an init script.
func TestMySQLMasterUser(t *testing.T) {
	f := newFakeDaemon(t)
	d := newDriver(t, f)
	ref := engines.Ref{Service: "rds", Region: "us-east-1", ID: "my1"}
	if _, _, err := d.Ensure(t.Context(), engines.Spec{
		Ref: ref, Kind: engines.MySQL, Version: "8.4.5", Username: "admin", Password: "it's-secret",
		Hosts: []string{"my1.example"},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, d, ref, engines.Available)
	c := f.byRef(ref.String())[0]
	sql := c.files["/docker-entrypoint-initdb.d/00-master-user.sql"]
	if c.image != "mysql:8.4.5" || env(c, "MYSQL_ROOT_PASSWORD") != "it's-secret" ||
		!strings.Contains(sql, "CREATE USER 'admin'@'%' IDENTIFIED BY 'it''s-secret'") ||
		!strings.Contains(sql, "GRANT ALL PRIVILEGES ON *.*") {
		t.Errorf("container %+v, init %q", c, sql)
	}
}

// An MSK cluster of three brokers is three containers in one KRaft quorum,
// each advertising the host port it is published on; a port someone else
// holds is retried with another.
func TestKafkaQuorum(t *testing.T) {
	f := newFakeDaemon(t)
	d := newDriver(t, f)
	var lc net.ListenConfig
	taken, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close() //nolint:errcheck // a test listener
	ports := make([]int, 0, 4)
	ports = append(ports, portOf(t, taken))
	for range 3 {
		ln, lerr := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if lerr != nil {
			t.Fatal(lerr)
		}
		ports = append(ports, portOf(t, ln))
		_ = ln.Close() //nolint:errcheck // freed for the broker
	}
	picks := 0
	d.pickPort = func() int { picks++; return ports[picks-1] }

	ref := engines.Ref{Service: "kafka", Region: "us-east-1", ID: "orders-1234"}
	hosts := []string{"b-1.orders", "b-2.orders", "b-3.orders"}
	if _, _, err := d.Ensure(t.Context(), engines.Spec{
		Ref: ref, Kind: engines.Kafka, Version: "3.9.x", Nodes: 3, Hosts: hosts, Port: 9092, Plaintext: true,
		Parameters: map[string]string{"auto.create.topics.enable": "true", "listeners": "nope"},
	}); err != nil {
		t.Fatal(err)
	}
	ep := waitFor(t, d, ref, engines.Available)
	if picks != 4 {
		t.Errorf("%d port picks, want 4 (one taken)", picks)
	}
	cs := f.byRef(ref.String())
	slices.SortFunc(cs, func(a, b *fakeContainer) int { return strings.Compare(a.name, b.name) })
	if len(cs) != 3 || len(ep.Addresses) != 3 {
		t.Fatalf("%d containers, endpoint %+v", len(cs), ep)
	}
	voters := env(cs[0], "KAFKA_CONTROLLER_QUORUM_VOTERS")
	for i, c := range cs {
		if c.image != "apache/kafka:3.9.2" || env(c, "KAFKA_NODE_ID") != strconv.Itoa(i+1) ||
			env(c, "KAFKA_CONTROLLER_QUORUM_VOTERS") != voters || !strings.Contains(voters, c.name+":9093") ||
			env(c, "CLUSTER_ID") != env(cs[0], "CLUSTER_ID") || len(env(c, "CLUSTER_ID")) != 22 {
			t.Errorf("broker %d: %q", i, c.env)
		}
		if adv := env(c, "KAFKA_ADVERTISED_LISTENERS"); !strings.HasPrefix(adv, "CLIENT://127.0.0.1:"+c.hostPort+",") {
			t.Errorf("broker %d advertises %q, published on %s", i, adv, c.hostPort)
		}
		if strconv.Itoa(int(ep.Addresses[i].Port)) != c.hostPort || ep.Addresses[i].Host != "127.0.0.1" {
			t.Errorf("address %d = %+v", i, ep.Addresses[i])
		}
		if env(c, "KAFKA_AUTO_CREATE_TOPICS_ENABLE") != "true" || strings.Contains(env(c, "KAFKA_LISTENERS"), "nope") {
			t.Errorf("broker %d configuration: %q", i, c.env)
		}
	}
}

// Engines not answering yet are Creating, with why; a container that
// exited is Failed.
func TestStatusReadsTheContainers(t *testing.T) {
	f := newFakeDaemon(t)
	f.answering = false
	d := newDriver(t, f)
	ref := engines.Ref{Service: "elasticache", Region: "us-east-1", ID: "c1"}
	if _, _, err := d.Ensure(t.Context(), engines.Spec{Ref: ref, Kind: engines.Valkey, Version: "8.2"}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); len(f.byRef(ref.String())) == 0 || d.busy(ref); {
		if time.Now().After(deadline) {
			t.Fatal("never created")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, st, _ := d.Status(t.Context(), ref); st.State != engines.Creating || !strings.Contains(st.Message, "PING") {
		t.Errorf("not answering: %+v", st)
	}
	f.mu.Lock()
	for _, c := range f.containers {
		c.stop()
		c.exitCode = 137
	}
	f.mu.Unlock()
	if _, st, _ := d.Status(
		t.Context(),
		ref,
	); st.State != engines.Failed ||
		!strings.Contains(st.Message, "exit code 137") {
		t.Errorf("exited: %+v", st)
	}
}

func (d *Driver) busy(ref engines.Ref) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.engines[ref]
	return e != nil && e.pending > 0
}

// What the driver cannot run as asked is refused, saying so, before
// anything is made.
func TestRefusals(t *testing.T) {
	f := newFakeDaemon(t)
	d := newDriver(t, f)
	ref := engines.Ref{Service: "kafka", Region: "us-east-1", ID: "k"}
	for name, spec := range map[string]engines.Spec{
		"tls cache":      {Ref: ref, Kind: engines.Valkey, Version: "8.0", TLS: true},
		"tls_plaintext":  {Ref: ref, Kind: engines.Kafka, Version: "3.9.x", TLS: true, Plaintext: true},
		"old kafka":      {Ref: ref, Kind: engines.Kafka, Version: "3.7.x"},
		"unknown mysql":  {Ref: ref, Kind: engines.MySQL, Version: "latest"},
		"unknown engine": {Ref: ref, Kind: "memcached", Version: "1.6"},
	} {
		_, _, err := d.Ensure(t.Context(), spec)
		if !errors.Is(err, engines.ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
		if spec.TLS && !strings.Contains(err.Error(), "plaintext") {
			t.Errorf("%s: the error does not say why: %v", name, err)
		}
	}
	if len(f.containers)+len(f.pulls)+len(f.networks) != 0 {
		t.Errorf("refusals made %v %v %v", f.containers, f.pulls, f.networks)
	}
	if err := d.Restart(t.Context(), ref); err == nil {
		t.Error("restarting no engine")
	}
}

// The driver's start removes what its owner left, and nobody else's.
func TestStartSweepsOnlyItsOwn(t *testing.T) {
	f := newFakeDaemon(t)
	f.images["x"] = true
	f.containers["mine"] = &fakeContainer{id: "mine", name: "mine", labels: map[string]string{labelOwner: "test-owner"}}
	f.containers["theirs"] = &fakeContainer{id: "theirs", name: "theirs", labels: map[string]string{labelOwner: "other"}}
	f.containers["plain"] = &fakeContainer{id: "plain", name: "plain"}
	f.volumes["mine"] = map[string]string{labelOwner: "test-owner"}
	f.volumes["theirs"] = map[string]string{labelOwner: "other"}
	newDriver(t, f)
	if _, ok := f.containers["mine"]; ok || len(f.containers) != 2 {
		t.Errorf("containers left: %v", f.containers)
	}
	if _, ok := f.volumes["theirs"]; !ok || len(f.volumes) != 1 {
		t.Errorf("volumes left: %v", f.volumes)
	}
}

func TestNewNeedsTheDaemon(t *testing.T) {
	if _, err := New(t.Context(), Config{Socket: "/nonexistent/docker.sock", Owner: "x"}); err == nil ||
		!strings.Contains(err.Error(), "/nonexistent/docker.sock") {
		t.Fatalf("New = %v", err)
	}
}

func TestNames(t *testing.T) {
	d := &Driver{owner: "o"}
	ref := engines.Ref{Service: "kafka", Region: "us-east-1", ID: "Orders_Cluster-8f1e2d3c-aaaa-bbbb-cccc-1234567890ab"}
	n := d.nodeName(ref, 2)
	if !strings.HasPrefix(n, "localaws-kafka-orders-cluster-8f1e2d3c-aaaa-b-") || !strings.HasSuffix(n, "-2") {
		t.Errorf("name %q", n)
	}
	if other := (&Driver{owner: "p"}).nodeName(ref, 2); other == n {
		t.Error("two owners' engines share a name")
	}
	if got := kafkaVar("log.retention-check_ms"); got != "KAFKA_LOG_RETENTION___CHECK__MS" {
		t.Errorf("kafkaVar = %q", got)
	}
}
