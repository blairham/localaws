// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package engines runs the AWS gateway's data-service engines (RDS for
// PostgreSQL and MySQL, ElastiCache for Valkey and Redis OSS, MSK) on
// Kubernetes, through the eks stack's services layer: each engine is an
// entry of a services file (config.RDS, config.ElastiCache, config.MSK)
// that the driver keeps in a Secret it owns and applies, merged with
// nothing else, as one services instance in its own namespace. The stack
// makes the engines' AWS names resolve in the cluster (its CoreDNS
// section); the driver adds a NodePort Service per endpoint so a host port
// can reach it (docs/eks/engines.md).
//
// The types here mirror the gateway's internal/engines contract, which
// this module cannot import: the gateway's cmd/gateway adapts one to the
// other, so the gateway itself never links a Kubernetes client.
package engines

import "strings"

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

// Ref names one engine: the service that owns it (rds, elasticache or
// kafka), its region, and the resource's identifier.
type Ref struct {
	Service string `json:"service"`
	Region  string `json:"region"`
	ID      string `json:"id"`
}

func (r Ref) String() string { return r.Service + "/" + r.Region + "/" + r.ID }

// Spec is an engine to run, as the gateway's services describe it.
//
//nolint:govet // fieldalignment: the fields keep internal/engines' order
type Spec struct {
	Parameters map[string]string `json:"parameters,omitempty"`
	Ref        `json:"ref"`
	AuthToken  string   `json:"authToken,omitempty"`
	Username   string   `json:"username,omitempty"`
	Password   string   `json:"password,omitempty"`
	Database   string   `json:"database,omitempty"`
	Version    string   `json:"version"`
	Kind       Kind     `json:"kind"`
	Hosts      []string `json:"hosts"`
	Nodes      int      `json:"nodes,omitempty"`
	StorageGiB int      `json:"storageGiB,omitempty"`
	Port       int32    `json:"port"`
	TLSPort    int32    `json:"tlsPort,omitempty"`
	TLS        bool     `json:"tls,omitempty"`
	Plaintext  bool     `json:"plaintext,omitempty"`
}

// Address is where a client reaches one node. An empty Host is the AWS
// name the service gave it, which the cluster's DNS answers.
type Address struct {
	Host    string
	Port    int32
	TLSPort int32
}

// Endpoint is an address for each of Spec.Hosts, in order.
type Endpoint struct {
	Addresses []Address
}

// State is where an engine is in its life.
type State string

// The states.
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
	State State
	// Message says why for Failed. Otherwise it lists HostPorts, so
	// whoever shows the status can say where the host reaches the engine.
	Message string
	// HostPorts are where the host reaches the engine's endpoints, once
	// the host port pool is mapped from the cluster's node.
	HostPorts []HostPort
}

// HostPort is one of an engine's endpoints as the host reaches it: the
// host port the node's NodePort is mapped to.
type HostPort struct {
	Name     string `json:"name"`
	Address  string `json:"address,omitempty"`
	Service  string `json:"service,omitempty"`
	StandIn  string `json:"standIn"`
	Port     int32  `json:"port"`
	NodePort int32  `json:"nodePort,omitempty"`
}

// describe lists hps for Status.Message.
func describe(hps []HostPort) string {
	parts := make([]string, 0, len(hps))
	for _, h := range hps {
		where := "no host port left in the pool"
		if h.Address != "" {
			where = h.Address
		}
		parts = append(parts, h.Name+":"+itoa(h.Port)+" from the host at "+where)
	}
	return strings.Join(parts, "; ")
}
