// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package elasticache

import (
	"net/http"
	"slices"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// The engines, and the family most of Valkey's versions share.
const (
	engineRedis   = "redis"
	engineValkey  = "valkey"
	familyValkey8 = "valkey8"
	disabled      = "disabled"
)

// cacheVersion is an engine version ElastiCache creates caches with here.
type cacheVersion struct {
	version string
	family  string
	// tls is whether the engine serves TLS here: the Redis OSS releases
	// before 6.0 had no TLS of their own.
	tls bool
}

// cacheEngine is an engine: its versions, oldest first, the last the
// default.
type cacheEngine struct {
	description string
	kind        engines.Kind
	versions    []cacheVersion
}

// cacheEngines are the engine versions ElastiCache offers for new caches:
// https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/supported-engine-versions.html
var cacheEngines = map[string]cacheEngine{
	engineValkey: {
		description: "Valkey",
		kind:        engines.Valkey,
		versions: []cacheVersion{
			{"7.2", "valkey7", true},
			{"8.0", familyValkey8, true},
			{"8.1", familyValkey8, true},
			{"8.2", familyValkey8, true},
		},
	},
	engineRedis: {
		description: "Redis OSS",
		kind:        engines.Redis,
		versions: []cacheVersion{
			{"4.0.10", "redis4.0", false},
			{"5.0.6", "redis5.0", false},
			{"6.0", "redis6.x", true},
			{"6.2", "redis6.x", true},
			{"7.0", "redis7", true},
			{"7.1", "redis7", true},
		},
	},
}

// resolveVersion is the version a cache runs for what was asked: a listed
// version, Redis OSS's "6.x" (6.2), or empty for the engine's default.
func resolveVersion(engine, asked string) (cacheVersion, error) {
	e, ok := cacheEngines[engine]
	if !ok {
		if engine == "memcached" {
			return cacheVersion{}, invalidValue("localaws's ElastiCache does not run Memcached.")
		}
		return cacheVersion{}, invalidValue("Invalid engine %q: valkey or redis.", engine)
	}
	if asked == "" {
		return e.versions[len(e.versions)-1], nil
	}
	if engine == engineRedis && asked == "6.x" {
		asked = "6.2"
	}
	if i := slices.IndexFunc(e.versions, func(v cacheVersion) bool { return v.version == asked }); i >= 0 {
		return e.versions[i], nil
	}
	return cacheVersion{}, invalidCombination("Cannot find version %s for %s", asked, engine)
}

type cacheEngineVersion struct {
	Engine                        string
	EngineVersion                 string
	CacheParameterGroupFamily     string
	CacheEngineDescription        string
	CacheEngineVersionDescription string
}

func (s *Service) describeCacheEngineVersions(r *http.Request) (any, error) {
	engine, version, fam := r.Form.Get("Engine"), r.Form.Get("EngineVersion"), r.Form.Get("CacheParameterGroupFamily")
	defaultOnly, _, err := boolParam(r, "DefaultOnly")
	if err != nil {
		return nil, err
	}
	out := []cacheEngineVersion{}
	for _, name := range sortedKeys(cacheEngines) {
		if engine != "" && engine != name {
			continue
		}
		e := cacheEngines[name]
		for i, v := range e.versions {
			switch {
			case version != "" && v.version != version && !strings.HasPrefix(v.version, version+"."):
				continue
			case fam != "" && v.family != fam:
				continue
			case defaultOnly && i != len(e.versions)-1:
				continue
			}
			out = append(out, cacheEngineVersion{
				Engine: name, EngineVersion: v.version, CacheParameterGroupFamily: v.family,
				CacheEngineDescription: e.description, CacheEngineVersionDescription: e.description + " " + v.version,
			})
		}
	}
	return struct {
		CacheEngineVersions []cacheEngineVersion `xml:"CacheEngineVersions>CacheEngineVersion"`
	}{out}, nil
}
