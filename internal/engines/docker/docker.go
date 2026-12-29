// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package docker is the engines driver that runs each engine as containers
// on a Docker daemon, through the Docker Engine API on its unix socket
// (stdlib only: no docker CLI, no SDK).
//
// Each engine node is one container of the official image pinned for its
// kind and version (images.go), on a user-defined network so nodes find
// each other by name: the gateway's own when it runs in a container on
// one, else a network the driver makes (and connects the gateway's
// container to). Its data is in a named volume per node, removed on
// Delete. Its port is published on 127.0.0.1 at a free host port, and the
// endpoint the services report is that address, for clients on the
// Docker host.
//
// Everything the driver makes is labeled with its owner (Config.Owner):
// Delete, disable and reset remove only an engine's own containers, and
// the driver's start and Close sweep only the owner's. The gateway keeps
// its state in memory, so whatever the owner's label is on at start is
// left from a gateway that is gone, and is removed.
//
// What it does not do, and says so by refusing the spec with
// engines.ErrUnsupported: TLS (ElastiCache transit encryption, and MSK's
// TLS and TLS_PLAINTEXT client traffic: a TLS_PLAINTEXT cluster serving
// only plaintext would advertise TLS brokers that do not answer), and
// in-place major version upgrades of a Postgres database.
//
// An MSK cluster of N brokers is N containers in one KRaft quorum, each a
// broker and a controller, so the N addresses it reports are N real
// brokers.
package docker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// DefaultSocket is the Docker daemon's socket on Linux and inside Docker
// Desktop's VM.
const DefaultSocket = "/var/run/docker.sock"

// Config configures a Driver.
type Config struct {
	// Log receives what the driver does in the background; nil discards.
	Log *slog.Logger
	// Socket is the Docker daemon's unix socket (DefaultSocket if empty).
	Socket string
	// Owner names the gateway on its engines' labels. Two gateways on one
	// daemon need different owners; empty is this host's name.
	Owner string
	// Network is the network engines run on; empty picks one (see the
	// package doc).
	Network string
}

// Driver runs engines as Docker containers. It implements engines.Engines.
type Driver struct {
	api     *api
	log     *slog.Logger
	engines map[engines.Ref]*engine
	// self is the gateway's own container when it runs in one.
	self *container
	// pickPort chooses a Kafka broker's host port; tests replace it.
	pickPort func() int
	owner    string
	network  string
	ops      sync.WaitGroup
	mu       sync.Mutex
	netMu    sync.Mutex
	// byName probes engines at their container's name on the network (the
	// gateway runs in a container there), not at their host port.
	byName     bool
	netReady   bool
	netCreated bool
	closed     bool
}

// engine is one engine the driver runs: its spec, and the operation
// (create, modify, restart, delete) in flight, if any.
type engine struct {
	err     error
	image   string
	hash    string
	phase   engines.State
	spec    engines.Spec
	pending int
	ops     sync.Mutex
	ready   bool
}

var _ engines.Engines = (*Driver)(nil)

// New connects to the daemon, removes what an earlier gateway of the same
// owner left, and returns the driver.
func New(ctx context.Context, cfg Config) (*Driver, error) {
	if cfg.Socket == "" {
		cfg.Socket = DefaultSocket
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	host, _ := os.Hostname() //nolint:errcheck // an empty name only means no container of our own is found
	if cfg.Owner == "" {
		cfg.Owner = host
	}
	if cfg.Owner == "" {
		return nil, errors.New("docker engines: no owner, and no host name to use for one")
	}
	d := &Driver{
		api: newAPI(cfg.Socket), log: cfg.Log, owner: cfg.Owner, engines: map[engines.Ref]*engine{},
		pickPort: randomPort,
	}
	var version struct {
		APIVersion string `json:"ApiVersion"`
	}
	if err := d.api.do(ctx, http.MethodGet, "/version", nil, &version); err != nil {
		return nil, fmt.Errorf("docker engines: the Docker daemon at %s: %w", cfg.Socket, err)
	}
	if host != "" {
		if c, err := d.api.inspect(ctx, host); err == nil && strings.HasPrefix(c.ID, host) {
			d.self = c
		}
	}
	d.byName = d.self != nil && d.self.HostConfig.NetworkMode != "host"
	d.network = cfg.Network
	if d.network != "" {
		d.netReady = true
	} else if d.self != nil {
		for _, name := range slices.Sorted(mapKeys(d.self.NetworkSettings.Networks)) {
			if name != "bridge" && name != "host" && name != "none" {
				d.network, d.netReady = name, true
				break
			}
		}
	}
	if d.network == "" {
		d.network = "localaws-engines-" + shortHash(d.owner)
	}
	if err := d.sweep(ctx); err != nil {
		return nil, fmt.Errorf("docker engines: removing what an earlier gateway left: %w", err)
	}
	return d, nil
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// randomPort is a host port for a Kafka broker, below Linux's ephemeral
// range, where the daemon's own picks come from. A taken one is retried.
func randomPort() int { return 20000 + rand.IntN(12000) } //nolint:gosec // not a secret

// Ensure implements engines.Engines.
func (d *Driver) Ensure(ctx context.Context, spec engines.Spec) (engines.Endpoint, engines.Status, error) {
	if spec.TLS {
		return engines.Endpoint{}, engines.Status{}, fmt.Errorf(
			"%w: localaws runs engines on Docker with plaintext clients only: turn off encryption in transit "+
				"(ElastiCache TransitEncryptionEnabled; MSK clientBroker PLAINTEXT), or run on Kubernetes",
			engines.ErrUnsupported,
		)
	}
	image, err := imageFor(spec)
	if err != nil {
		return engines.Endpoint{}, engines.Status{}, err
	}
	spec.Nodes = nodeCount(spec)
	hash := configHash(spec, image)

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return engines.Endpoint{}, engines.Status{}, errors.New("docker engines: the driver is closed")
	}
	e := d.engines[spec.Ref]
	switch {
	case e == nil || e.phase == engines.Deleting:
		if e == nil {
			e = &engine{}
			d.engines[spec.Ref] = e
		}
		e.spec, e.image, e.hash, e.phase, e.ready, e.err = spec, image, hash, engines.Creating, false, nil
		d.start(ctx, e, func(ctx context.Context) error { return d.create(ctx, spec, image) })
	case e.hash == hash && e.spec.Password == spec.Password:
		// Nothing to change.
		return engines.Endpoint{}, engines.Status{State: e.phase}, nil
	default:
		old := e.spec
		if spec.Kind == engines.Postgres && postgresMajor(image) != postgresMajor(e.image) {
			return engines.Endpoint{}, engines.Status{}, fmt.Errorf(
				"%w: the Docker engine driver does not upgrade a Postgres database to another major version",
				engines.ErrUnsupported,
			)
		}
		remake := e.hash != hash
		e.spec, e.image, e.hash, e.phase, e.ready, e.err = spec, image, hash, engines.Modifying, false, nil
		d.start(ctx, e, func(ctx context.Context) error { return d.modify(ctx, old, spec, image, remake) })
	}
	return engines.Endpoint{}, engines.Status{State: e.phase}, nil
}

// start runs op in the background, after the engine's earlier operations.
// d.mu is held. It outlives the request that asked for it, so it keeps
// only the request's values, not its cancellation.
func (d *Driver) start(ctx context.Context, e *engine, op func(ctx context.Context) error) {
	e.pending++
	d.ops.Add(1)
	bg := context.WithoutCancel(ctx)
	go func() {
		defer d.ops.Done()
		e.ops.Lock()
		defer e.ops.Unlock()
		// Pulling an image is most of it.
		ctx, cancel := context.WithTimeout(bg, 15*time.Minute)
		defer cancel()
		err := op(ctx)
		d.mu.Lock()
		defer d.mu.Unlock()
		e.pending--
		ref := e.spec.Ref
		if err != nil {
			// What failed and why is the engine's Failed status, which the
			// service reports; the log carries no request data (names,
			// credentials) of its own.
			d.log.Error("an engine operation failed; the resource's status says why", "phase", string(e.phase))
			e.err = err
			return
		}
		if e.phase == engines.Deleting && e.pending == 0 && d.engines[ref] == e {
			delete(d.engines, ref)
		}
	}()
}

// create makes the network if need be, pulls the image and starts every
// node.
func (d *Driver) create(ctx context.Context, spec engines.Spec, image string) error {
	if err := d.ensureNetwork(ctx); err != nil {
		return err
	}
	if err := d.api.pull(ctx, image); err != nil {
		return err
	}
	for i := range nodeCount(spec) {
		if err := d.createNode(ctx, spec, image, i); err != nil {
			return err
		}
	}
	return nil
}

// createNode creates and starts the i'th node. A Kafka broker's host port
// is chosen before it starts, since it advertises it; one another process
// took is retried with another.
func (d *Driver) createNode(ctx context.Context, spec engines.Spec, image string, i int) error {
	labels := d.labels(spec, i)
	for attempt := 0; ; attempt++ {
		hostPort := 0
		if spec.Kind == engines.Kafka {
			hostPort = d.pickPort()
		}
		n := d.nodeFor(spec, image, i, hostPort)
		if err := d.api.createVolume(ctx, n.name, labels); err != nil {
			return err
		}
		id, err := d.api.create(ctx, n.name, d.createBody(spec, n, i, d.network))
		if err != nil {
			return err
		}
		for name, data := range n.files {
			if cerr := d.api.copyFile(ctx, id, n.initDir, name, data); cerr != nil {
				return cerr
			}
		}
		err = d.api.start(ctx, id)
		if err == nil {
			return nil
		}
		taken := strings.Contains(err.Error(), "already allocated") || strings.Contains(err.Error(), "address already in use")
		if !taken || hostPort == 0 || attempt >= 20 {
			return err
		}
		if rerr := d.api.removeContainer(ctx, id); rerr != nil {
			return rerr
		}
	}
}

// modify brings a running engine in line with spec: a database's new
// master password is set in the running engine, and anything else makes
// the nodes again on their volumes.
func (d *Driver) modify(ctx context.Context, old, spec engines.Spec, image string, remake bool) error {
	if old.Password != spec.Password && (spec.Kind == engines.Postgres || spec.Kind == engines.MySQL) {
		if err := d.setPassword(ctx, old, spec); err != nil {
			return err
		}
	}
	if !remake {
		return nil
	}
	if err := d.api.pull(ctx, image); err != nil {
		return err
	}
	if err := d.removeContainers(ctx, spec.Ref); err != nil {
		return err
	}
	// The volumes of nodes no longer run go too.
	for i := nodeCount(spec); i < nodeCount(old); i++ {
		if err := d.api.removeVolume(ctx, d.nodeName(spec.Ref, i)); err != nil {
			return err
		}
	}
	for i := range nodeCount(spec) {
		if err := d.createNode(ctx, spec, image, i); err != nil {
			return err
		}
	}
	return nil
}

// setPassword sets the master user's new password in the running database.
func (d *Driver) setPassword(ctx context.Context, old, spec engines.Spec) error {
	var cmd []string
	switch spec.Kind {
	case engines.Postgres:
		// The official image trusts local connections.
		cmd = []string{
			"psql", "-v", "ON_ERROR_STOP=1", "-U", old.Username, "-d", postgres, "-c",
			"ALTER USER " + sqlIdent(spec.Username) + " WITH PASSWORD " + sqlString(spec.Password),
		}
	case engines.MySQL:
		cmd = []string{
			"mysql", "-u" + old.Username, "-p" + old.Password, "-e",
			"ALTER USER " + sqlString(spec.Username) + "@'%' IDENTIFIED BY " + sqlString(spec.Password),
		}
	default:
		return nil
	}
	name := d.nodeName(spec.Ref, 0)
	code, err := d.api.exec(ctx, name, cmd)
	if err != nil {
		return fmt.Errorf("setting the master password: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("setting the master password: %s exited with code %d", cmd[0], code)
	}
	return nil
}

// Restart implements engines.Engines.
func (d *Driver) Restart(ctx context.Context, ref engines.Ref) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.engines[ref]
	if e == nil || e.phase == engines.Deleting {
		return fmt.Errorf("docker engines: no engine %s", ref)
	}
	if d.closed {
		return errors.New("docker engines: the driver is closed")
	}
	e.phase, e.ready, e.err = engines.Restarting, false, nil
	d.start(ctx, e, func(ctx context.Context) error {
		ids, err := d.api.list(ctx, labelOwner+"="+d.owner, labelRef+"="+ref.String())
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := d.api.restart(ctx, id); err != nil {
				return err
			}
		}
		return nil
	})
	return nil
}

// Delete implements engines.Engines.
func (d *Driver) Delete(ctx context.Context, ref engines.Ref) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.engines[ref]
	if e == nil || e.phase == engines.Deleting && e.err == nil {
		return nil
	}
	e.phase, e.ready, e.err = engines.Deleting, false, nil
	if d.closed {
		// Close removes everything the owner has once the operations end.
		return nil
	}
	d.start(ctx, e, func(ctx context.Context) error {
		if err := d.removeContainers(ctx, ref); err != nil {
			return err
		}
		vols, err := d.api.volumes(ctx, labelOwner+"="+d.owner, labelRef+"="+ref.String())
		if err != nil {
			return err
		}
		for _, v := range vols {
			if err := d.api.removeVolume(ctx, v); err != nil {
				return err
			}
		}
		return nil
	})
	return nil
}

func (d *Driver) removeContainers(ctx context.Context, ref engines.Ref) error {
	ids, err := d.api.list(ctx, labelOwner+"="+d.owner, labelRef+"="+ref.String())
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := d.api.removeContainer(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// Status implements engines.Engines: the phase of an operation in flight,
// else the containers' state and whether every node answers its protocol.
func (d *Driver) Status(ctx context.Context, ref engines.Ref) (engines.Endpoint, engines.Status, error) {
	d.mu.Lock()
	e := d.engines[ref]
	if e == nil {
		d.mu.Unlock()
		return engines.Endpoint{}, engines.Status{State: engines.Gone}, nil
	}
	spec, phase, pending, wasReady, hash := e.spec, e.phase, e.pending, e.ready, e.hash
	failed := ""
	if e.err != nil {
		failed = e.err.Error()
	}
	d.mu.Unlock()

	if failed != "" {
		return engines.Endpoint{}, engines.Status{State: engines.Failed, Message: failed}, nil
	}
	if phase == engines.Deleting {
		return engines.Endpoint{}, engines.Status{State: engines.Deleting}, nil
	}
	nodes, err := d.nodes(ctx, spec)
	if pending > 0 {
		return endpointOf(spec, nodes), engines.Status{State: phase}, nil
	}
	if err != nil {
		return engines.Endpoint{}, engines.Status{}, err
	}
	ep := endpointOf(spec, nodes)
	if msg := notRunning(spec, nodes); msg != "" {
		return ep, engines.Status{State: engines.Failed, Message: msg}, nil
	}
	for i, n := range nodes {
		addr := d.probeAddr(spec, i, n)
		if err := probe(ctx, spec, addr); err != nil {
			if wasReady {
				return ep, engines.Status{State: engines.Failed, Message: "the engine stopped answering: " + err.Error()}, nil
			}
			return ep, engines.Status{State: phase, Message: "waiting for the engine to answer: " + err.Error()}, nil
		}
	}
	d.mu.Lock()
	if d.engines[ref] == e && e.pending == 0 && e.hash == hash {
		e.ready, e.phase = true, engines.Available
	}
	d.mu.Unlock()
	return ep, engines.Status{State: engines.Available}, nil
}

// notRunning says why the engine's containers are not all there and
// running, or is empty.
func notRunning(spec engines.Spec, nodes []*container) string {
	if len(nodes) != nodeCount(spec) {
		return fmt.Sprintf("%d of the engine's %d containers are there", len(nodes), nodeCount(spec))
	}
	for _, n := range nodes {
		if n.State.Running {
			continue
		}
		msg := fmt.Sprintf("container %s is %s (exit code %d)",
			strings.TrimPrefix(n.Name, "/"), n.State.Status, n.State.ExitCode)
		if n.State.Error != "" {
			msg += ": " + n.State.Error
		}
		return msg
	}
	return ""
}

// nodes are the engine's containers, in node order.
func (d *Driver) nodes(ctx context.Context, spec engines.Spec) ([]*container, error) {
	ids, err := d.api.list(ctx, labelOwner+"="+d.owner, labelRef+"="+spec.String())
	if err != nil {
		return nil, err
	}
	var out []*container
	for _, id := range ids {
		c, err := d.api.inspect(ctx, id)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b *container) int {
		x, _ := strconv.Atoi(a.Config.Labels[labelNode]) //nolint:errcheck // our own label
		y, _ := strconv.Atoi(b.Config.Labels[labelNode]) //nolint:errcheck // our own label
		return x - y
	})
	return out, nil
}

// hostPort is the host port a node's engine port is published on, or 0.
func hostPort(spec engines.Spec, c *container) int32 {
	for _, b := range c.NetworkSettings.Ports[strconv.Itoa(enginePort(spec.Kind))+"/tcp"] {
		if p, err := strconv.ParseInt(b.HostPort, 10, 32); err == nil && p > 0 {
			return int32(p)
		}
	}
	return 0
}

// endpointOf is an address on 127.0.0.1 for each of the spec's hosts: the
// i'th node's, the last node's for a host past them (a cache's reader
// endpoint is its first replica, or the primary with none).
func endpointOf(spec engines.Spec, nodes []*container) engines.Endpoint {
	if len(nodes) == 0 {
		return engines.Endpoint{}
	}
	n := max(len(spec.Hosts), 1)
	ep := engines.Endpoint{Addresses: make([]engines.Address, n)}
	for i := range n {
		p := hostPort(spec, nodes[min(i, len(nodes)-1)])
		if p == 0 {
			return engines.Endpoint{}
		}
		ep.Addresses[i] = engines.Address{Host: "127.0.0.1", Port: p}
	}
	return ep
}

// probeAddr is where the gateway reaches the i'th node: from a container
// on the network, its address there (by IP: a container connected to the
// network after it started may not resolve names on it), else its host
// port.
func (d *Driver) probeAddr(spec engines.Spec, i int, c *container) string {
	if d.byName {
		host := d.nodeName(spec.Ref, i)
		if ip := c.NetworkSettings.Networks[d.network].IPAddress; ip != "" {
			host = ip
		}
		return net.JoinHostPort(host, strconv.Itoa(enginePort(spec.Kind)))
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(hostPort(spec, c))))
}

// ensureNetwork makes the driver's network, once, and connects the
// gateway's container to it.
func (d *Driver) ensureNetwork(ctx context.Context) error {
	d.netMu.Lock()
	defer d.netMu.Unlock()
	if d.netReady {
		return nil
	}
	n, err := d.api.network(ctx, d.network)
	switch {
	case isNotFound(err):
		err = d.api.createNetwork(ctx, d.network, map[string]string{labelManaged: managedBy, labelOwner: d.owner})
		if err != nil && !isStatus(err, http.StatusConflict) {
			return err
		}
	case err != nil:
		return err
	case n.Labels[labelOwner] != d.owner:
		return fmt.Errorf("docker engines: a network named %s is there, and this gateway did not make it", d.network)
	}
	d.netCreated = true
	if d.self != nil && d.byName {
		if _, ok := d.self.NetworkSettings.Networks[d.network]; !ok {
			if err := d.api.connect(ctx, d.network, d.self.ID); err != nil && !isStatus(err, http.StatusForbidden) {
				return fmt.Errorf("docker engines: connecting the gateway to %s: %w", d.network, err)
			}
		}
	}
	d.netReady = true
	return nil
}

// sweep removes every container and volume of the owner's.
func (d *Driver) sweep(ctx context.Context) error {
	ids, err := d.api.list(ctx, labelOwner+"="+d.owner)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, d.api.removeContainer(ctx, id))
	}
	vols, err := d.api.volumes(ctx, labelOwner+"="+d.owner)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, v := range vols {
		errs = append(errs, d.api.removeVolume(ctx, v))
	}
	return errors.Join(errs...)
}

// Shutdown waits for the operations in flight, then removes every
// container, volume and the network the driver made. ctx bounds the
// removal; the driver runs nothing after it.
func (d *Driver) Shutdown(ctx context.Context) error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.ops.Wait()
	err := d.sweep(ctx)
	d.netMu.Lock()
	defer d.netMu.Unlock()
	if d.netCreated {
		var disconnectErr error
		if d.self != nil && d.byName {
			disconnectErr = d.api.disconnect(ctx, d.network, d.self.ID)
		}
		if rerr := d.api.removeNetwork(ctx, d.network); rerr != nil {
			err = errors.Join(err, rerr, disconnectErr)
		}
	}
	return err
}
