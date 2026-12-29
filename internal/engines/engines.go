// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package engines is how the data services' control planes (RDS,
// ElastiCache, MSK) run the real engines behind their resources: Postgres
// and MySQL, Redis OSS and Valkey, Kafka. A service keeps its resources'
// control-plane state itself and asks a driver to start, inspect and stop
// each engine; the status it reports (creating, then available) is the
// driver's, never assumed.
//
// A driver runs engines where the gateway's session can: on Kubernetes as
// workloads in the cluster, on Docker as containers. With neither, None
// refuses every engine, so the control planes still answer and say what is
// missing. The package is stdlib only, as the gateway is: a driver that
// needs a client library lives outside internal/gateway's dependencies and
// is handed in.
package engines

import (
	"context"
	"errors"
)

// Engines starts, inspects and stops the engines behind a data service's
// resources. Implementations are safe for concurrent use.
type Engines interface {
	// Ensure starts the engine spec describes, or brings a running one in
	// line with it (a new master password, say), and returns at once: the
	// engine reports Creating until it serves, which Status then reads.
	// The endpoint is as far as it is known; Status has the final one.
	Ensure(ctx context.Context, spec Spec) (Endpoint, Status, error)
	// Status is the engine's state and where it is reached. An engine the
	// driver has never started, or has finished deleting, is Gone.
	Status(ctx context.Context, ref Ref) (Endpoint, Status, error)
	// Restart restarts a running engine (RDS's RebootDBInstance), which
	// reports Restarting until it serves again.
	Restart(ctx context.Context, ref Ref) error
	// Delete stops the engine and discards its data, and returns at once:
	// it reports Deleting, then Gone. Deleting an engine that is gone is
	// not an error.
	Delete(ctx context.Context, ref Ref) error
}

// ErrNoDriver is what None returns: the gateway has no driver to run
// engines with. Services answer it with their own error code.
var ErrNoDriver = errors.New(
	"localaws runs database, cache and Kafka engines only with a driver: " +
		"install the AWS pack on a Kubernetes session with the eks add-on, " +
		"or on Docker with the pack option engines=true",
)

// Kind is an engine.
type Kind string

// The engines.
const (
	Postgres Kind = "postgres"
	MySQL    Kind = "mysql"
	Redis    Kind = "redis"
	Valkey   Kind = "valkey"
	Kafka    Kind = "kafka"
)

// Ref names one engine: the service that owns it (its signing name, rds,
// elasticache or kafka), the region it is in, and the resource's
// identifier within those, so no two services' engines collide.
type Ref struct {
	Service string
	Region  string
	ID      string
}

func (r Ref) String() string { return r.Service + "/" + r.Region + "/" + r.ID }

// Spec is an engine to run.
type Spec struct {
	Parameters map[string]string
	Ref
	AuthToken  string
	Username   string
	Password   string
	Database   string
	Version    string
	Kind       Kind
	Hosts      []string
	Nodes      int
	StorageGiB int
	Port       int32
	TLS        bool
	Plaintext  bool
}

// Address is where a client reaches one node.
type Address struct {
	Host string
	Port int32
}

// Endpoint is where clients reach an engine: an address for each of
// Spec.Hosts, in order. An address with an empty Host means the driver
// answers on the service's name for it; the service then reports that name
// with the address's port.
type Endpoint struct {
	Addresses []Address
}

// At is the i'th address, or the zero Address.
func (e Endpoint) At(i int) Address {
	if i < 0 || i >= len(e.Addresses) {
		return Address{}
	}
	return e.Addresses[i]
}

// State is where an engine is in its life.
type State string

// The states, which each service spells its own way.
const (
	Creating   State = "creating"
	Available  State = "available"
	Restarting State = "restarting"
	Modifying  State = "modifying"
	Deleting   State = "deleting"
	Failed     State = "failed"
	Gone       State = "gone"
)

// Status is an engine's state, and for Failed why.
type Status struct {
	State   State
	Message string
}

// None is the driver of a gateway that cannot run engines: every Ensure is
// ErrNoDriver, and no engine ever exists.
func None() Engines { return none{} }

type none struct{}

func (none) Ensure(context.Context, Spec) (Endpoint, Status, error) {
	return Endpoint{}, Status{}, ErrNoDriver
}

func (none) Status(context.Context, Ref) (Endpoint, Status, error) {
	return Endpoint{}, Status{State: Gone}, nil
}

func (none) Restart(context.Context, Ref) error { return ErrNoDriver }

func (none) Delete(context.Context, Ref) error { return nil }
