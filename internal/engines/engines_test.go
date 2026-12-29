// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines_test

import (
	"errors"
	"testing"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

func TestNoneRefusesEveryEngine(t *testing.T) {
	n := engines.None()
	ref := engines.Ref{Service: "rds", Region: "us-east-1", ID: "db1"}
	if _, _, err := n.Ensure(
		t.Context(),
		engines.Spec{Ref: ref, Kind: engines.Postgres},
	); !errors.Is(
		err,
		engines.ErrNoDriver,
	) {
		t.Fatalf("Ensure = %v", err)
	}
	if _, st, err := n.Status(t.Context(), ref); err != nil || st.State != engines.Gone {
		t.Fatalf("Status = %v %v", st, err)
	}
	if err := n.Delete(t.Context(), ref); err != nil {
		t.Fatalf("Delete = %v", err)
	}
}

func TestFakeLifecycle(t *testing.T) {
	f := engines.NewFake()
	ref := engines.Ref{Service: "kafka", Region: "us-east-1", ID: "orders"}
	ep, st, err := f.Ensure(
		t.Context(),
		engines.Spec{Ref: ref, Kind: engines.Kafka, Port: 9092, Hosts: []string{"b-1", "b-2"}},
	)
	if err != nil || st.State != engines.Creating || len(ep.Addresses) != 2 || ep.At(1).Port != 9092 ||
		ep.At(1).Host != "" {
		t.Fatalf("Ensure = %+v %+v %v", ep, st, err)
	}
	f.Available()
	if _, st, _ := f.Status(t.Context(), ref); st.State != engines.Available {
		t.Fatalf("after Available: %v", st)
	}
	if err := f.Restart(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if err := f.Delete(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if len(f.Running()) != 0 {
		t.Fatalf("running after Delete: %v", f.Running())
	}
	f.Available()
	if _, st, _ := f.Status(t.Context(), ref); st.State != engines.Gone {
		t.Fatalf("after deleting: %v", st)
	}
	if err := f.Restart(t.Context(), ref); err == nil {
		t.Fatal("restarted a gone engine")
	}
	calls := f.Calls(false)
	ops := make([]string, 0, len(calls))
	for _, c := range calls {
		ops = append(ops, c.Op)
	}
	if len(ops) != 4 || ops[0] != "Ensure" || ops[3] != "Restart" {
		t.Fatalf("calls = %v", ops)
	}
}
