// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rds

import (
	"slices"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// engineInfo is an engine RDS offers here: its versions (oldest first, the
// last the default), the port it listens on, and its limits.
type engineInfo struct {
	description string
	kind        engines.Kind
	versions    []string
	maxUser     int
	maxPassword int
	maxDBName   int
	port        int32
}

// supported are the engines and versions RDS creates instances with here:
// the versions RDS offers in standard support, each a release the
// official image stands in for.
// https://docs.aws.amazon.com/AmazonRDS/latest/PostgreSQLReleaseNotes/postgresql-release-calendar.html
// https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/MySQL.Concepts.VersionMgmt.html
var supported = map[string]engineInfo{
	"postgres": {
		description: "PostgreSQL",
		kind:        engines.Postgres,
		port:        5432,
		maxUser:     63,
		maxPassword: 128,
		maxDBName:   63,
		versions:    []string{"14.18", "15.13", "16.9", "17.5"},
	},
	"mysql": {
		description: "MySQL Community Edition",
		kind:        engines.MySQL,
		port:        3306,
		maxUser:     32,
		maxPassword: 41,
		maxDBName:   64,
		versions:    []string{"8.0.41", "8.0.42", "8.4.4", "8.4.5"},
	},
}

// family is a version's DB parameter group family: postgres16, mysql8.0.
func family(engine, version string) string {
	if engine == "postgres" {
		major, _, _ := strings.Cut(version, ".")
		return engine + major
	}
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return engine + version
	}
	return engine + parts[0] + "." + parts[1]
}

// resolveVersion is the version an instance runs for what CreateDBInstance
// asked: a full version as listed, or a major (Postgres "16", MySQL
// "8.0"), which is that major's newest. Empty is the engine's default.
func resolveVersion(engine, asked string) (string, bool) {
	info := supported[engine]
	if asked == "" {
		return info.versions[len(info.versions)-1], true
	}
	if slices.Contains(info.versions, asked) {
		return asked, true
	}
	for i := len(info.versions) - 1; i >= 0; i-- {
		if strings.HasPrefix(info.versions[i], asked+".") {
			return info.versions[i], true
		}
	}
	return "", false
}

// families are every parameter group family the engines have.
func families() []string {
	var out []string
	for name, e := range supported {
		for _, v := range e.versions {
			if f := family(name, v); !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out
}

// engineOfFamily is the engine a family is of, or "".
func engineOfFamily(f string) string {
	for name, e := range supported {
		for _, v := range e.versions {
			if family(name, v) == f {
				return name
			}
		}
	}
	return ""
}
