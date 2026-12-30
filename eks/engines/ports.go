// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
)

// PortRange is First to Last, inclusive.
type PortRange struct {
	First, Last int32
}

// The pools' defaults: the host ports localcloud maps from the kind node
// (approved range 4510-4559), and the NodePorts they map to, one for one.
var (
	DefaultHostPorts = PortRange{First: 4510, Last: 4559}
	DefaultNodePorts = PortRange{First: 30510, Last: 30559}
)

// NoPorts is the empty pool, "none": no endpoint gets a NodePort, so every
// engine is reached in the cluster only. Its Size is 0, so the host and
// node pools must both be none.
var NoPorts = PortRange{First: -1, Last: -2}

// ParsePortRange reads first-last, as 4510-4559, or none ([NoPorts]).
func ParsePortRange(s string) (PortRange, error) {
	if strings.TrimSpace(s) == "none" {
		return NoPorts, nil
	}
	a, b, ok := strings.Cut(s, "-")
	first, err1 := strconv.ParseUint(strings.TrimSpace(a), 10, 16)
	last, err2 := strconv.ParseUint(strings.TrimSpace(b), 10, 16)
	if !ok || err1 != nil || err2 != nil || first == 0 || last < first {
		return PortRange{}, fmt.Errorf("port range %q: want first-last, as 4510-4559, or none", s)
	}
	return PortRange{First: int32(first), Last: int32(last)}, nil //nolint:gosec // parsed as 16 bits
}

func (r PortRange) String() string {
	if r == NoPorts {
		return "none"
	}
	return itoa(r.First) + "-" + itoa(r.Last)
}

// Size is how many ports the range holds.
func (r PortRange) Size() int { return int(r.Last-r.First) + 1 }

// allocate gives each of hps without a NodePort the lowest free one in the
// pool, and its host address; one that already has a NodePort keeps it.
// When the pool runs out, the rest get none: the engine still runs, reached
// in the cluster only.
func (d *Driver) allocate(hps, prev []HostPort) []HostPort {
	used := map[int32]bool{}
	for _, r := range d.records {
		for _, h := range r.Ports {
			used[h.NodePort] = true
		}
	}
	for i := range hps {
		if j := slices.IndexFunc(prev, func(p HostPort) bool {
			return p.Name == hps[i].Name && p.Port == hps[i].Port && p.NodePort != 0
		}); j >= 0 {
			hps[i].NodePort = prev[j].NodePort
		}
		used[hps[i].NodePort] = true
	}
	for i := range hps {
		if hps[i].NodePort == 0 {
			hps[i].NodePort = d.freeNodePort(used)
		}
	}
	for i := range hps {
		hps[i].Address = ""
		if np := hps[i].NodePort; np != 0 {
			host := d.opts.HostPorts.First + (np - d.opts.NodePorts.First)
			hps[i].Address = net.JoinHostPort(d.opts.HostAddress, itoa(host))
		}
	}
	return hps
}

// freeNodePort takes the pool's lowest port not in used, or 0 when there is
// none.
func (d *Driver) freeNodePort(used map[int32]bool) int32 {
	for np := d.opts.NodePorts.First; np <= d.opts.NodePorts.Last; np++ {
		if !used[np] {
			used[np] = true
			return np
		}
	}
	return 0
}

// hostPorts are an engine's endpoints, each on the stand-in Service its
// name resolves to: one per host name and port (an MSK broker serving
// plaintext and TLS has two).
func hostPorts(sp Spec, standIns map[string]string) []HostPort {
	var out []HostPort
	for _, h := range sp.Hosts {
		for i, port := range []int32{sp.Port, sp.TLSPort} {
			if port == 0 {
				continue
			}
			svc := standIns[h]
			suffix := "-host"
			if i == 1 {
				suffix = "-host-tls"
			}
			out = append(out, HostPort{Name: h, Port: port, StandIn: svc, Service: serviceName(svc, suffix)})
		}
	}
	return out
}

// serviceName is base+suffix as a Service name: at most 63 characters, a
// hash standing in for what is cut.
func serviceName(base, suffix string) string {
	if len(base)+len(suffix) <= 63 {
		return base + suffix
	}
	sum := sha256.Sum256([]byte(base))
	keep := 63 - len(suffix) - 9
	return strings.TrimRight(base[:keep], "-") + "-" + hex.EncodeToString(sum[:4]) + suffix
}
