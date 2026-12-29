// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import "testing"

// group is a set of cases from the approved list.
type group struct {
	name  string
	cases []namedCase
}

// namedCase is one case: a method of the target, named Test* so that it
// reports its own lines (it is a subtest, not a helper).
type namedCase struct {
	run  func(*target, *testing.T)
	name string
}

// TestParity runs every case against the target. CI's "S3 parity" job
// fails unless cases passed (it counts the --- PASS lines), so a run that
// ran nothing never reads as green.
func TestParity(t *testing.T) {
	tg := getTarget(t)
	tg.waitReady(t)
	t.Logf("target %s at %s (auth %v, restart %v)", tg.name, tg.endpoint, tg.auth, tg.restart != nil)
	groups := []group{
		{name: "Core", cases: coreCases},
		{name: "Multipart", cases: multipartCases},
		{name: "Presigned", cases: presignCases},
		{name: "Versioning", cases: versioningCases},
		{name: "Auth", cases: authCases},
		{name: "Durability", cases: durabilityCases},
		{name: "Sync", cases: syncCases},
	}
	for _, g := range groups {
		t.Run(g.name, func(t *testing.T) {
			for _, c := range g.cases {
				t.Run(c.name, func(t *testing.T) { c.run(tg, t) })
			}
		})
	}
}
