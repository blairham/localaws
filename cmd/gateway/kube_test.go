// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	kubeengines "github.com/localcloud-io/localcloud-aws/eks/engines"
	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// recorder is a kube driver that records what reaches it.
type recorder struct {
	refs []kubeengines.Ref
	spec kubeengines.Spec
}

func (r *recorder) Ensure(_ context.Context, sp kubeengines.Spec) (kubeengines.Endpoint, kubeengines.Status, error) {
	r.spec = sp
	return kubeengines.Endpoint{Addresses: []kubeengines.Address{{Port: 9092, TLSPort: 9094}}},
		kubeengines.Status{State: kubeengines.Creating, Message: "b-1:9092 from the host at 127.0.0.1:4510"}, nil
}

func (r *recorder) Status(_ context.Context, ref kubeengines.Ref) (kubeengines.Endpoint, kubeengines.Status, error) {
	r.refs = append(r.refs, ref)
	return kubeengines.Endpoint{}, kubeengines.Status{State: kubeengines.Gone}, nil
}

func (r *recorder) Restart(_ context.Context, ref kubeengines.Ref) error {
	r.refs = append(r.refs, ref)
	return nil
}

func (r *recorder) Delete(_ context.Context, ref kubeengines.Ref) error {
	r.refs = append(r.refs, ref)
	return nil
}

// Every field crosses the adapter: a field added to one contract and not
// the other fails here.
func TestTheKubeAdapterCarriesEveryField(t *testing.T) {
	sp := engines.Spec{
		Parameters: map[string]string{"num.partitions": "3"},
		Ref:        engines.Ref{Service: "kafka", Region: "us-east-1", ID: "events-1"},
		AuthToken:  "token", Username: "u", Password: "p", Database: "d", Version: "3.9.x", Kind: engines.Kafka,
		Hosts: []string{"b-1", "b-2"}, Nodes: 2, StorageGiB: 10, Port: 9092, TLSPort: 9094, TLS: true, Plaintext: true,
	}
	if n, m := reflect.TypeFor[engines.Spec]().NumField(), reflect.TypeFor[kubeengines.Spec]().NumField(); n != m {
		t.Fatalf("engines.Spec has %d fields, kubeengines.Spec %d", n, m)
	}
	r := &recorder{}
	k := kubeDriver{r}
	ep, st, err := k.Ensure(t.Context(), sp)
	if err != nil {
		t.Fatal(err)
	}
	got := reflect.ValueOf(r.spec)
	want := reflect.ValueOf(sp)
	for i := range want.NumField() {
		name := want.Type().Field(i).Name
		if g, w := got.FieldByName(name), want.Field(i); !g.IsValid() || stringOf(g) != stringOf(w) {
			t.Errorf("%s: got %v, want %v", name, stringOf(g), stringOf(w))
		}
	}
	if ep.At(0) != (engines.Address{Port: 9092, TLSPort: 9094}) || st.State != engines.Creating ||
		!strings.Contains(st.Message, "127.0.0.1:4510") {
		t.Errorf("Ensure = %+v, %+v", ep, st)
	}
	if _, st, _ = k.Status(t.Context(), sp.Ref); st.State != engines.Gone {
		t.Errorf("Status = %+v", st)
	}
	_ = k.Restart(t.Context(), sp.Ref) //nolint:errcheck // the recorder never fails
	_ = k.Delete(t.Context(), sp.Ref)  //nolint:errcheck // the recorder never fails
	for _, ref := range r.refs {
		if ref != (kubeengines.Ref{Service: "kafka", Region: "us-east-1", ID: "events-1"}) {
			t.Errorf("ref = %+v", ref)
		}
	}
}

func stringOf(v reflect.Value) string {
	if !v.IsValid() {
		return "<none>"
	}
	return fmt.Sprint(v.Interface())
}

// The two contracts spell every kind and state the same.
func TestTheKubeAdapterKeepsKindsAndStates(t *testing.T) {
	for _, k := range []engines.Kind{engines.Postgres, engines.MySQL, engines.Redis, engines.Valkey, engines.Kafka} {
		if string(kubeSpec(engines.Spec{Kind: k}).Kind) != string(k) {
			t.Errorf("kind %s", k)
		}
	}
	for _, s := range []kubeengines.State{
		kubeengines.Creating, kubeengines.Available, kubeengines.Restarting, kubeengines.Modifying,
		kubeengines.Deleting, kubeengines.Failed, kubeengines.Gone,
	} {
		want := map[kubeengines.State]engines.State{
			kubeengines.Creating: engines.Creating, kubeengines.Available: engines.Available,
			kubeengines.Restarting: engines.Restarting, kubeengines.Modifying: engines.Modifying,
			kubeengines.Deleting: engines.Deleting, kubeengines.Failed: engines.Failed, kubeengines.Gone: engines.Gone,
		}[s]
		if got := fromKubeStatus(kubeengines.Status{State: s}).State; got != want {
			t.Errorf("state %s became %s", s, got)
		}
	}
}

// Outside a pod, -engines kube does not start, and says why.
func TestServeKubeNeedsAPod(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	err := serve(t.Context(), config{
		listen: "127.0.0.1:0", logFormat: "text", quiet: true, engines: "kube",
		hostPorts: kubeengines.DefaultHostPorts, nodePorts: kubeengines.DefaultNodePorts,
	}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "only in a pod") {
		t.Fatalf("serve = %v", err)
	}
}
