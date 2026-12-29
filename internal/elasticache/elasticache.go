// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package elasticache emulates Amazon ElastiCache's control plane for
// Valkey and Redis OSS (query protocol, API version 2015-02-02):
// replication groups with cluster mode disabled (a primary and up to five
// replicas), single-node Redis OSS cache clusters, cache subnet groups,
// engine versions and tags. Each replication group or cache cluster is a
// real engine, which an engines driver runs; its status is the engine's.
//
// Not here: cluster mode enabled, users and user groups, serverless caches,
// global datastores, snapshots and Memcached. Their actions are
// InvalidAction, and the options that ask for them are
// InvalidParameterCombination.
package elasticache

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

// Name is ElastiCache's signing name, which names its engines.
const Name = "elasticache"

const (
	xmlns            = "http://elasticache.amazonaws.com/doc/2015-02-02/"
	defaultPort      = 6379
	defaultNodeType  = "cache.t3.micro"
	maxNodes         = 6
	statusAvailable  = "available"
	statusCreating   = "creating"
	statusDeleting   = "deleting"
	statusFailed     = "create-failed"
	closeEngineGrace = 30 * time.Second
)

// none is the result of an operation whose response carries no result
// element: QueryService writes the bare response for a nil result.
var none any

// Service is the ElastiCache emulator.
type Service struct {
	engines engines.Engines
	regions map[string]*region
	awsproto.QueryService
	mu sync.Mutex
}

type region struct {
	groups       map[string]*replicationGroup
	clusters     map[string]*cacheCluster // standalone ones; a group's members are its own
	subnetGroups map[string]*subnetGroup
}

// New returns an ElastiCache emulator whose caches run on drv.
func New(drv engines.Engines) *Service {
	s := &Service{engines: drv, regions: map[string]*region{}}
	ops := map[string]awsproto.QueryOp{
		"CreateReplicationGroup":      s.createReplicationGroup,
		"DescribeReplicationGroups":   s.describeReplicationGroups,
		"ModifyReplicationGroup":      s.modifyReplicationGroup,
		"DeleteReplicationGroup":      s.deleteReplicationGroup,
		"CreateCacheCluster":          s.createCacheCluster,
		"DescribeCacheClusters":       s.describeCacheClusters,
		"DeleteCacheCluster":          s.deleteCacheCluster,
		"DescribeCacheEngineVersions": s.describeCacheEngineVersions,
		"CreateCacheSubnetGroup":      s.createSubnetGroup,
		"DescribeCacheSubnetGroups":   s.describeSubnetGroups,
		"ModifyCacheSubnetGroup":      s.modifySubnetGroup,
		"DeleteCacheSubnetGroup":      s.deleteSubnetGroup,
		"AddTagsToResource":           s.addTags,
		"RemoveTagsFromResource":      s.removeTags,
		"ListTagsForResource":         s.listTags,
	}
	for name, op := range ops {
		ops[name] = s.locked(op)
	}
	s.QueryService = awsproto.QueryService{XMLNS: xmlns, Ops: ops}
	return s
}

// locked runs op holding the service's lock, engine calls included: a
// driver's calls start work and return.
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
			groups:       map[string]*replicationGroup{},
			clusters:     map[string]*cacheCluster{},
			subnetGroups: map[string]*subnetGroup{},
		}
		s.regions[name] = reg
	}
	return reg
}

// Close deletes every cache's engine: the service is disabled or reset.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), closeEngineGrace)
	defer cancel()
	var errs []error
	for _, reg := range s.regions {
		for _, g := range reg.groups {
			errs = append(errs, s.engines.Delete(ctx, g.ref()))
		}
		for _, c := range reg.clusters {
			errs = append(errs, s.engines.Delete(ctx, c.ref()))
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

func engineError(err error) error {
	if errors.Is(err, engines.ErrNoDriver) || errors.Is(err, engines.ErrUnsupported) {
		return invalidCombination("%v", err)
	}
	return awsproto.Errorf(http.StatusInternalServerError, "InternalFailure", "the engine: %v", err)
}

// ---- parameters ----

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

func list(r *http.Request, prefix, member string) []string {
	params := awsproto.IndexedParams(r.Form, prefix+"."+member)
	out := make([]string, 0, len(params))
	for _, p := range params {
		out = append(out, p[""])
	}
	return out
}

// idPattern is ElastiCache's rule for replication group and cluster
// identifiers: a letter, then letters, digits and hyphens, never two
// hyphens together or one at the end.
var idPattern = regexp.MustCompile(`^[a-zA-Z](?:[a-zA-Z0-9]|-[a-zA-Z0-9])*$`)

func checkID(what, id string, maxLen int) error {
	if id == "" {
		return invalidValue("The parameter %s must be provided and must not be blank.", what)
	}
	if len(id) > maxLen || !idPattern.MatchString(id) {
		return invalidValue("The parameter %s is not a valid identifier: it must begin with a letter, hold only "+
			"letters, digits and hyphens, be at most %d characters, and not end with a hyphen or hold two "+
			"consecutive hyphens.", what, maxLen)
	}
	return nil
}

// checkAuthToken applies ElastiCache's AUTH token rules: 16 to 128
// printable characters, no @, " or /, and only with transit encryption.
func checkAuthToken(token string, tls bool) error {
	if token == "" {
		return nil
	}
	if !tls {
		return invalidCombination("The AUTH token is only supported when encryption-in-transit is enabled.")
	}
	if len(token) < 16 || len(token) > 128 || strings.ContainsAny(token, `@"/`) {
		return invalidValue("The AUTH token must be 16 to 128 printable characters, without @, \" or /.")
	}
	for _, c := range token {
		if c < 0x21 || c > 0x7e {
			return invalidValue("The AUTH token must be 16 to 128 printable characters, without @, \" or /.")
		}
	}
	return nil
}

// stateName is an engine's state in ElastiCache's words.
func stateName(st engines.Status, deleting bool) string {
	if deleting {
		return statusDeleting
	}
	switch st.State {
	case engines.Available:
		return statusAvailable
	case engines.Modifying:
		return "modifying"
	case engines.Restarting:
		return "rebooting cache cluster nodes"
	case engines.Deleting:
		return statusDeleting
	case engines.Failed, engines.Gone:
		return statusFailed
	}
	return statusCreating
}

// endpointDomain is the part of a cache's endpoint names after its
// identifier: <hash>.<region short>.cache.amazonaws.com.
func endpointDomain(regionName string) string {
	return awsproto.DNSHash(Name+"/"+regionName, 6) + "." + awsproto.RegionShort(regionName) + ".cache.amazonaws.com"
}

type endpoint struct {
	Address string
	Port    int32
}

// address is the i'th node's address: the driver's, or the name given it
// with the engine's port.
func address(ep engines.Endpoint, i int, host string, port int32) *endpoint {
	a := ep.At(i)
	if a.Host == "" {
		a.Host = host
	}
	if a.Port == 0 {
		a.Port = port
	}
	return &endpoint{Address: a.Host, Port: a.Port}
}

// ---- tags ----

// Tag is an ElastiCache tag, as the wire carries it.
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
	if len(parts) != 7 || parts[0] != "arn" || parts[2] != Name || parts[3] != awsproto.Region(r) {
		return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidARN", "%s is not a valid ARN in this region.", arn)
	}
	reg := s.region(r)
	name := parts[6]
	switch parts[5] {
	case "replicationgroup":
		if g, ok := reg.groups[name]; ok {
			return &g.tags, nil
		}
		return nil, groupNotFound(name)
	case "cluster":
		if c, ok := reg.clusters[name]; ok {
			return &c.tags, nil
		}
		return nil, clusterNotFound(name)
	case "subnetgroup":
		if g, ok := reg.subnetGroups[name]; ok {
			return &g.tags, nil
		}
		return nil, subnetGroupNotFound(name)
	}
	return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidARN", "localaws's ElastiCache does not tag %s.", arn)
}

type tagList struct {
	TagList []Tag `xml:"TagList>Tag"`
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
	return tagList{*have}, nil
}

func (s *Service) removeTags(r *http.Request) (any, error) {
	keys := list(r, "TagKeys", "member")
	have, err := s.tagged(r)
	if err != nil {
		return nil, err
	}
	*have = slices.DeleteFunc(*have, func(t Tag) bool { return slices.Contains(keys, t.Key) })
	return tagList{*have}, nil
}

func (s *Service) listTags(r *http.Request) (any, error) {
	have, err := s.tagged(r)
	if err != nil {
		return nil, err
	}
	return tagList{*have}, nil
}

// ---- cache subnet groups ----

// subnetGroup is a cache subnet group, stored as named: engines run where
// the driver puts them, not in a VPC.
type subnetGroup struct {
	name, arn, description string
	subnets                []string
	tags                   []Tag
}

type cacheSubnetGroup struct {
	CacheSubnetGroupName        string
	CacheSubnetGroupDescription string
	ARN                         string
	Subnets                     []subnet `xml:"Subnets>Subnet"`
}

type subnet struct {
	SubnetIdentifier       string
	SubnetAvailabilityZone struct{ Name string }
}

func (g *subnetGroup) wire() cacheSubnetGroup {
	out := cacheSubnetGroup{CacheSubnetGroupName: g.name, CacheSubnetGroupDescription: g.description, ARN: g.arn}
	regionName := strings.SplitN(g.arn, ":", 5)[3]
	for i, id := range g.subnets {
		sn := subnet{SubnetIdentifier: id}
		sn.SubnetAvailabilityZone.Name = regionName + string(rune('a'+i%3))
		out.Subnets = append(out.Subnets, sn)
	}
	return out
}

var subnetGroupNamePattern = regexp.MustCompile(`^[a-zA-Z0-9-]{1,255}$`)

func subnetGroupNotFound(name string) error {
	return awsproto.Errorf(http.StatusBadRequest, "CacheSubnetGroupNotFoundFault",
		"Cache subnet group %s not found.", name)
}

func (s *Service) createSubnetGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	name := strings.ToLower(r.Form.Get("CacheSubnetGroupName"))
	if !subnetGroupNamePattern.MatchString(name) || name == "default" {
		return nil, invalidValue("The parameter CacheSubnetGroupName is not a valid name: letters, digits " +
			"and hyphens, and not default.")
	}
	if _, ok := reg.subnetGroups[name]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, "CacheSubnetGroupAlreadyExists",
			"Cache subnet group %s already exists.", name)
	}
	desc := r.Form.Get("CacheSubnetGroupDescription")
	if desc == "" {
		return nil, invalidValue("The parameter CacheSubnetGroupDescription must be provided and must not be blank.")
	}
	subnets := list(r, "SubnetIds", "SubnetIdentifier")
	if len(subnets) == 0 {
		return nil, invalidValue("The parameter SubnetIds must be provided and must not be empty.")
	}
	tags, err := parseTags(r)
	if err != nil {
		return nil, err
	}
	g := &subnetGroup{
		name: name, description: desc, subnets: subnets, tags: tags,
		arn: awsproto.ARN(Name, awsproto.Region(r), "subnetgroup:"+name),
	}
	reg.subnetGroups[name] = g
	return struct{ CacheSubnetGroup cacheSubnetGroup }{g.wire()}, nil
}

func (s *Service) describeSubnetGroups(r *http.Request) (any, error) {
	reg := s.region(r)
	want := strings.ToLower(r.Form.Get("CacheSubnetGroupName"))
	out := []cacheSubnetGroup{}
	for _, name := range sortedKeys(reg.subnetGroups) {
		if want == "" || want == name {
			out = append(out, reg.subnetGroups[name].wire())
		}
	}
	if want != "" && len(out) == 0 {
		return nil, subnetGroupNotFound(want)
	}
	return struct {
		CacheSubnetGroups []cacheSubnetGroup `xml:"CacheSubnetGroups>CacheSubnetGroup"`
	}{out}, nil
}

func (s *Service) modifySubnetGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	name := strings.ToLower(r.Form.Get("CacheSubnetGroupName"))
	g, ok := reg.subnetGroups[name]
	if !ok {
		return nil, subnetGroupNotFound(name)
	}
	if subnets := list(r, "SubnetIds", "SubnetIdentifier"); len(subnets) > 0 {
		g.subnets = subnets
	}
	if d := r.Form.Get("CacheSubnetGroupDescription"); d != "" {
		g.description = d
	}
	return struct{ CacheSubnetGroup cacheSubnetGroup }{g.wire()}, nil
}

func (s *Service) deleteSubnetGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	name := strings.ToLower(r.Form.Get("CacheSubnetGroupName"))
	if _, ok := reg.subnetGroups[name]; !ok {
		return nil, subnetGroupNotFound(name)
	}
	s.prune(r, reg)
	for _, g := range reg.groups {
		if g.subnetGroup == name {
			return nil, inUse(name)
		}
	}
	for _, c := range reg.clusters {
		if c.subnetGroup == name {
			return nil, inUse(name)
		}
	}
	delete(reg.subnetGroups, name)
	return none, nil
}

func inUse(name string) error {
	return awsproto.Errorf(http.StatusBadRequest, "CacheSubnetGroupInUse",
		"Cache subnet group %s is currently in use by a cache cluster.", name)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
