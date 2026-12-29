// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package rds emulates Amazon RDS's control plane for PostgreSQL and MySQL
// DB instances (query protocol, API version 2014-10-31): instances, DB
// subnet groups and DB parameter groups, and tags. Each instance is a real
// engine, which an engines driver runs; the instance's status is the
// engine's. Subnet and parameter groups are stored, not applied.
//
// Not here: Aurora (DB clusters), snapshots, read replicas, Multi-AZ, IAM
// database authentication, passwords managed in Secrets Manager, and
// proxies. Their actions are InvalidAction, and the options that ask for
// them are InvalidParameterCombination.
package rds

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// Name is RDS's signing name, which names its engines.
const Name = "rds"

const (
	xmlns            = "http://rds.amazonaws.com/doc/2014-10-31/"
	defaultStorage   = 20
	maxStorage       = 65536
	minPort          = 1150
	idAlphabet       = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	statusAvailable  = "available"
	statusDeleting   = "deleting"
	statusCreating   = "creating"
	closeEngineGrace = 30 * time.Second
)

// none is the result of an operation whose response carries no result
// element: QueryService writes the bare response for a nil result.
var none any

// Service is the RDS emulator.
type Service struct {
	engines engines.Engines
	regions map[string]*region
	awsproto.QueryService
	mu sync.Mutex
}

// region is one region's resources.
type region struct {
	instances    map[string]*instance
	subnetGroups map[string]*subnetGroup
	paramGroups  map[string]*paramGroup
}

// New returns an RDS emulator whose instances run on drv.
func New(drv engines.Engines) *Service {
	s := &Service{engines: drv, regions: map[string]*region{}}
	ops := map[string]awsproto.QueryOp{
		"CreateDBInstance":         s.createDBInstance,
		"DescribeDBInstances":      s.describeDBInstances,
		"DeleteDBInstance":         s.deleteDBInstance,
		"RebootDBInstance":         s.rebootDBInstance,
		"ModifyDBInstance":         s.modifyDBInstance,
		"DescribeDBEngineVersions": s.describeDBEngineVersions,
		"AddTagsToResource":        s.addTags,
		"RemoveTagsFromResource":   s.removeTags,
		"ListTagsForResource":      s.listTags,
	}
	s.groupOps(ops)
	for name, op := range ops {
		ops[name] = s.locked(op)
	}
	s.QueryService = awsproto.QueryService{XMLNS: xmlns, Ops: ops}
	return s
}

// locked runs op holding the service's lock. Engine calls are made with it
// held too: a driver's calls are quick (it starts work and returns), and an
// instance's state then changes in one place.
func (s *Service) locked(op awsproto.QueryOp) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return op(r)
	}
}

func (s *Service) region(r *http.Request) *region {
	name := awsproto.Region(r)
	reg, ok := s.regions[name]
	if !ok {
		reg = &region{
			instances:    map[string]*instance{},
			subnetGroups: map[string]*subnetGroup{},
			paramGroups:  map[string]*paramGroup{},
		}
		s.regions[name] = reg
	}
	return reg
}

// Close deletes every instance's engine: the service is disabled or reset,
// and its engines go with it.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), closeEngineGrace)
	defer cancel()
	var errs []error
	for _, reg := range s.regions {
		for _, in := range reg.instances {
			errs = append(errs, s.engines.Delete(ctx, in.ref()))
		}
	}
	s.regions = map[string]*region{}
	return errors.Join(errs...)
}

// ---- errors ----

func invalidValue(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "InvalidParameterValue", format, args...)
}

func invalidCombination(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "InvalidParameterCombination", format, args...)
}

func instanceNotFound(id string) error {
	return awsproto.Errorf(http.StatusNotFound, "DBInstanceNotFound", "DBInstance %s not found.", id)
}

func invalidState(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "InvalidDBInstanceState", format, args...)
}

// engineError is a driver's error as RDS answers it.
func engineError(err error) error {
	if errors.Is(err, engines.ErrNoDriver) || errors.Is(err, engines.ErrUnsupported) {
		return invalidCombination("%v", err)
	}
	return awsproto.Errorf(http.StatusInternalServerError, "InternalFailure", "the engine: %v", err)
}

// ---- parameters ----

// boolParam is a boolean parameter, and whether it was given.
func boolParam(r *http.Request, name string) (bool, bool, error) {
	v := r.Form.Get(name)
	if v == "" {
		return false, false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, true, invalidValue("%s must be true or false, not %q", name, v)
	}
	return b, true, nil
}

// intParam is an integer parameter, or def when it is absent.
func intParam(r *http.Request, name string, def int) (int, error) {
	v := r.Form.Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, invalidValue("%s must be an integer, not %q", name, v)
	}
	return n, nil
}

// list is a list parameter: Prefix.Member.1, Prefix.Member.2, ...
func list(r *http.Request, prefix, member string) []string {
	params := awsproto.IndexedParams(r.Form, prefix+"."+member)
	out := make([]string, 0, len(params))
	for _, p := range params {
		out = append(out, p[""])
	}
	return out
}

// identifierPattern is RDS's rule for instance identifiers and parameter
// group names: a letter, then letters, digits and hyphens, never two
// hyphens together or one at the end.
var identifierPattern = regexp.MustCompile(`^[a-zA-Z](?:[a-zA-Z0-9]|-[a-zA-Z0-9])*$`)

func checkIdentifier(what, id string, maxLen int) error {
	if id == "" {
		return invalidValue("The parameter %s must be provided and must not be blank.", what)
	}
	if len(id) > maxLen || !identifierPattern.MatchString(id) {
		return invalidValue(
			"The parameter %s is not a valid identifier. Identifiers must begin with a letter; "+
				"must contain only ASCII letters, digits, and hyphens; and must not end with a hyphen "+
				"or contain two consecutive hyphens.", what,
		)
	}
	return nil
}

var (
	userPattern   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)
	dbNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)
)

func checkPassword(info engineInfo, pw string) error {
	if len(pw) < 8 || len(pw) > info.maxPassword {
		return invalidValue("The parameter MasterUserPassword is not a valid password because it is shorter "+
			"than 8 characters or longer than %d.", info.maxPassword)
	}
	if strings.ContainsAny(pw, `/"@ `) {
		return invalidValue("The parameter MasterUserPassword is not a valid password. " +
			"Only printable ASCII characters besides '/', '@', '\"', ' ' may be used.")
	}
	for _, c := range pw {
		if c < 0x21 || c > 0x7e {
			return invalidValue("The parameter MasterUserPassword is not a valid password. " +
				"Only printable ASCII characters besides '/', '@', '\"', ' ' may be used.")
		}
	}
	return nil
}

// ---- tags ----

// Tag is an RDS tag, as the wire carries it.
type Tag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

func parseTags(r *http.Request) ([]Tag, error) {
	var tags []Tag
	for _, t := range awsproto.IndexedParams(r.Form, "Tags.Tag") {
		if t["Key"] == "" {
			return nil, invalidValue("A tag's Key must not be empty.")
		}
		if strings.HasPrefix(strings.ToLower(t["Key"]), "aws:") {
			return nil, invalidValue("Tag keys may not begin with aws:.")
		}
		tags = mergeTags(tags, []Tag{{Key: t["Key"], Value: t["Value"]}})
	}
	return tags, nil
}

func mergeTags(have, add []Tag) []Tag {
	for _, t := range add {
		if i := slices.IndexFunc(have, func(h Tag) bool { return h.Key == t.Key }); i >= 0 {
			have[i].Value = t.Value
		} else {
			have = append(have, t)
		}
	}
	return have
}

// tagged finds the tags of the resource an ARN names.
func (s *Service) tagged(r *http.Request) (*[]Tag, error) {
	arn := r.Form.Get("ResourceName")
	parts := strings.SplitN(arn, ":", 7)
	if len(parts) != 7 || parts[0] != "arn" || parts[2] != Name {
		return nil, invalidValue("The specified resource name does not match an RDS resource in this region.")
	}
	reg := s.region(r)
	if parts[3] != awsproto.Region(r) {
		return nil, invalidValue("The specified resource name does not match an RDS resource in this region.")
	}
	name := parts[6]
	switch parts[5] {
	case "db":
		if in, ok := reg.instances[name]; ok {
			return &in.tags, nil
		}
		return nil, instanceNotFound(name)
	case "subgrp":
		if g, ok := reg.subnetGroups[name]; ok {
			return &g.tags, nil
		}
		return nil, subnetGroupNotFound(name)
	case "pg":
		if g, ok := reg.paramGroups[name]; ok {
			return &g.tags, nil
		}
		return nil, paramGroupNotFound(name)
	}
	return nil, invalidValue("localaws's RDS does not tag %s resources.", parts[5])
}

func (s *Service) addTags(r *http.Request) (any, error) {
	tags, err := parseTags(r)
	if err != nil {
		return nil, err
	}
	have, err := s.tagged(r)
	if err != nil {
		return nil, err
	}
	*have = mergeTags(*have, tags)
	return none, nil
}

func (s *Service) removeTags(r *http.Request) (any, error) {
	keys := list(r, "TagKeys", "member")
	have, err := s.tagged(r)
	if err != nil {
		return nil, err
	}
	*have = slices.DeleteFunc(*have, func(t Tag) bool { return slices.Contains(keys, t.Key) })
	return none, nil
}

func (s *Service) listTags(r *http.Request) (any, error) {
	have, err := s.tagged(r)
	if err != nil {
		return nil, err
	}
	return struct {
		TagList []Tag `xml:"TagList>Tag"`
	}{*have}, nil
}

// ---- engine versions ----

type dbEngineVersion struct {
	Engine                     string
	EngineVersion              string
	DBParameterGroupFamily     string
	DBEngineDescription        string
	DBEngineVersionDescription string
	MajorEngineVersion         string
	Status                     string
	SupportsReadReplica        bool
}

func (s *Service) describeDBEngineVersions(r *http.Request) (any, error) {
	engine, version, fam := r.Form.Get("Engine"), r.Form.Get("EngineVersion"), r.Form.Get("DBParameterGroupFamily")
	defaultOnly, _, err := boolParam(r, "DefaultOnly")
	if err != nil {
		return nil, err
	}
	out := []dbEngineVersion{}
	names := make([]string, 0, len(supported))
	for name := range supported {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if engine != "" && engine != name {
			continue
		}
		info := supported[name]
		for i, v := range info.versions {
			f := family(name, v)
			switch {
			case version != "" && v != version && !strings.HasPrefix(v, version+"."):
				continue
			case fam != "" && f != fam:
				continue
			case defaultOnly && i != len(info.versions)-1:
				continue
			}
			out = append(out, dbEngineVersion{
				Engine:                     name,
				EngineVersion:              v,
				DBParameterGroupFamily:     f,
				DBEngineDescription:        info.description,
				DBEngineVersionDescription: info.description + " " + v,
				MajorEngineVersion:         strings.TrimPrefix(f, name),
				Status:                     statusAvailable,
				SupportsReadReplica:        false,
			})
		}
	}
	return struct {
		DBEngineVersions []dbEngineVersion `xml:"DBEngineVersions>DBEngineVersion"`
	}{out}, nil
}

// endpointHost is an instance's endpoint name:
// <id>.<hash>.<region>.rds.amazonaws.com.
func endpointHost(regionName, id string) string {
	return id + "." + awsproto.DNSHash(Name+"/"+regionName, 12) + "." + regionName + ".rds.amazonaws.com"
}
