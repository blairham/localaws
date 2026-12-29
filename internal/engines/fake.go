// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
)

// Fake is a driver for tests: it runs nothing, records every call, and
// keeps each engine in the state a test puts it in. An engine starts
// Creating; Available, Finish or SetState moves it on.
type Fake struct {
	engines map[Ref]*fakeEngine
	// Host, when set, is the host every address is reported on (a docker
	// driver's 127.0.0.1), each node on its own port from BasePort up;
	// unset, addresses keep the service's names and the spec's port.
	Host     string
	calls    []Call
	BasePort int32
	mu       sync.Mutex
}

// Call is one call a Fake received.
type Call struct {
	Ref  Ref
	Op   string
	Spec Spec
}

type fakeEngine struct {
	status Status
	spec   Spec
}

// NewFake returns a Fake with no engines.
func NewFake() *Fake { return &Fake{engines: map[Ref]*fakeEngine{}} }

var _ Engines = (*Fake)(nil)

func (f *Fake) record(c Call) { f.calls = append(f.calls, c) }

// Ensure implements Engines: a new engine is Creating, a running one keeps
// its state and takes the new spec.
func (f *Fake) Ensure(_ context.Context, spec Spec) (Endpoint, Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	spec.Parameters = maps.Clone(spec.Parameters)
	spec.Hosts = slices.Clone(spec.Hosts)
	f.record(Call{Op: "Ensure", Ref: spec.Ref, Spec: spec})
	e, ok := f.engines[spec.Ref]
	if !ok || e.status.State == Gone {
		e = &fakeEngine{status: Status{State: Creating}}
		f.engines[spec.Ref] = e
	}
	e.spec = spec
	return f.endpoint(e), e.status, nil
}

// Status implements Engines.
func (f *Fake) Status(_ context.Context, ref Ref) (Endpoint, Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "Status", Ref: ref})
	e, ok := f.engines[ref]
	if !ok {
		return Endpoint{}, Status{State: Gone}, nil
	}
	return f.endpoint(e), e.status, nil
}

// Restart implements Engines: the engine is Restarting.
func (f *Fake) Restart(_ context.Context, ref Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "Restart", Ref: ref})
	e, ok := f.engines[ref]
	if !ok || e.status.State == Gone {
		return fmt.Errorf("engines: no engine %s", ref)
	}
	e.status = Status{State: Restarting}
	return nil
}

// Delete implements Engines: the engine is Deleting.
func (f *Fake) Delete(_ context.Context, ref Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(Call{Op: "Delete", Ref: ref})
	if e, ok := f.engines[ref]; ok && e.status.State != Gone {
		e.status = Status{State: Deleting}
	}
	return nil
}

func (f *Fake) endpoint(e *fakeEngine) Endpoint {
	n := max(len(e.spec.Hosts), 1)
	out := Endpoint{Addresses: make([]Address, n)}
	for i := range out.Addresses {
		if f.Host == "" {
			out.Addresses[i] = Address{Port: e.spec.Port, TLSPort: e.spec.TLSPort}
			continue
		}
		port := f.BasePort + int32(i) //nolint:gosec // a handful of nodes
		out.Addresses[i] = Address{Host: f.Host, Port: port}
		if e.spec.TLSPort != 0 {
			out.Addresses[i].TLSPort = port + 100
		}
	}
	return out
}

// SetState puts an engine in a state, as the real engine would move.
func (f *Fake) SetState(ref Ref, s Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.engines[ref]; ok {
		e.status = s
	}
}

// Available marks every engine that is Creating, Restarting or Modifying
// Available, as engines that came up, and every Deleting one Gone.
func (f *Fake) Available() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.engines {
		switch e.status.State {
		case Creating, Restarting, Modifying:
			e.status = Status{State: Available}
		case Deleting:
			e.status = Status{State: Gone}
		}
	}
}

// Spec is the spec an engine was last ensured with, and whether it exists.
func (f *Fake) Spec(ref Ref) (Spec, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.engines[ref]
	if !ok || e.status.State == Gone {
		return Spec{}, false
	}
	return e.spec, true
}

// Calls are the calls received so far, Status calls left out unless
// withStatus.
func (f *Fake) Calls(withStatus bool) []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Call
	for _, c := range f.calls {
		if withStatus || c.Op != "Status" {
			out = append(out, c)
		}
	}
	return out
}

// Running are the engines that exist and are not Deleting, sorted.
func (f *Fake) Running() []Ref {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Ref
	for ref, e := range f.engines {
		if e.status.State != Gone && e.status.State != Deleting {
			out = append(out, ref)
		}
	}
	slices.SortFunc(out, func(a, b Ref) int {
		switch {
		case a.String() < b.String():
			return -1
		case a.String() > b.String():
			return 1
		}
		return 0
	})
	return out
}
