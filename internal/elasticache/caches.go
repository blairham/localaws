// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package elasticache

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// cache is what a replication group and a cache cluster share: an engine,
// and the settings it runs with.
type cache struct {
	created        time.Time
	endpoint       engines.Endpoint
	engineStatus   engines.Status
	version        cacheVersion
	id             string
	arn            string
	region         string
	engine         string
	nodeType       string
	subnetGroup    string
	authToken      string
	securityGroups []string
	tags           []Tag
	hosts          []string
	nodes          int
	port           int32
	tls            bool
	deleting       bool
}

func (c *cache) ref() engines.Ref {
	return engines.Ref{Service: Name, Region: c.region, ID: c.id}
}

func (c *cache) spec() engines.Spec {
	return engines.Spec{
		Ref:       c.ref(),
		Kind:      cacheEngines[c.engine].kind,
		Version:   c.version.version,
		AuthToken: c.authToken,
		Hosts:     c.hosts,
		Port:      c.port,
		Nodes:     c.nodes,
		TLS:       c.tls,
	}
}

func (c *cache) status() string { return stateName(c.engineStatus, c.deleting) }

// serving reports whether the cache has reached its engine once, so its
// endpoints are reported.
func (c *cache) serving() bool {
	st := c.status()
	return st != statusCreating && st != statusFailed
}

// refresh reads the engine's state; false is a deleted cache whose engine
// is gone.
func (s *Service) refresh(r *http.Request, c *cache) bool {
	ep, st, err := s.engines.Status(r.Context(), c.ref())
	if err != nil {
		return true
	}
	if st.State == engines.Gone && c.deleting {
		return false
	}
	c.engineStatus = st
	if len(ep.Addresses) > 0 {
		c.endpoint = ep
	}
	return true
}

// prune drops the caches whose deletion finished.
func (s *Service) prune(r *http.Request, reg *region) {
	for id, g := range reg.groups {
		if g.deleting && !s.refresh(r, &g.cache) {
			delete(reg.groups, id)
		}
	}
	for id, c := range reg.clusters {
		if c.deleting && !s.refresh(r, &c.cache) {
			delete(reg.clusters, id)
		}
	}
}

// taken reports whether a cluster identifier is in use: a cache cluster's,
// or a replication group's or one of its members'.
func taken(reg *region, id string) bool {
	if _, ok := reg.clusters[id]; ok {
		return true
	}
	for _, g := range reg.groups {
		if g.id == id || strings.HasPrefix(id, g.id+"-") && len(id) == len(g.id)+4 {
			return true
		}
	}
	return false
}

// configure reads what replication groups and cache clusters share.
func (s *Service) configure(r *http.Request, reg *region, c *cache) error {
	var err error
	if c.version, err = resolveVersion(c.engine, r.Form.Get("EngineVersion")); err != nil {
		return err
	}
	if c.nodeType = r.Form.Get("CacheNodeType"); c.nodeType == "" {
		c.nodeType = defaultNodeType
	} else if !strings.HasPrefix(c.nodeType, "cache.") {
		return invalidValue("Invalid CacheNodeType: %s", c.nodeType)
	}
	if c.tls, _, err = boolParam(r, "TransitEncryptionEnabled"); err != nil {
		return err
	}
	if c.tls && !c.version.tls {
		return invalidCombination("localaws runs %s %s without TLS: choose 6.0 or later for encryption in transit.",
			cacheEngines[c.engine].description, c.version.version)
	}
	c.authToken = r.Form.Get("AuthToken")
	err = checkAuthToken(c.authToken, c.tls)
	if err != nil {
		return err
	}
	port, err := intParam(r, "Port", defaultPort)
	if err != nil {
		return err
	}
	if port < 1 || port > 65535 {
		return invalidValue("Invalid port %d.", port)
	}
	c.port = int32(port) //nolint:gosec // checked above
	if c.subnetGroup = strings.ToLower(r.Form.Get("CacheSubnetGroupName")); c.subnetGroup != "" {
		if _, ok := reg.subnetGroups[c.subnetGroup]; !ok {
			return subnetGroupNotFound(c.subnetGroup)
		}
	}
	c.securityGroups = list(r, "SecurityGroupIds", "SecurityGroupId")
	if c.tags, err = parseTags(r); err != nil {
		return err
	}
	return refuseOutOfScope(r)
}

// refuseOutOfScope refuses the options that ask for what localaws's
// ElastiCache does not do.
func refuseOutOfScope(r *http.Request) error {
	for _, p := range []string{
		"SnapshotName", "SnapshotArns.SnapshotArn.1", "GlobalReplicationGroupId", "UserGroupIds.member.1",
		"CacheParameterGroupName", "ServerlessCacheSnapshotName",
	} {
		if r.Form.Get(p) != "" {
			name, _, _ := strings.Cut(p, ".")
			return invalidCombination("localaws's ElastiCache does not support %s.", name)
		}
	}
	return nil
}

type securityGroupMembership struct {
	SecurityGroupID string `xml:"SecurityGroupId"`
	Status          string
}

func memberships(ids []string) []securityGroupMembership {
	out := make([]securityGroupMembership, 0, len(ids))
	for _, id := range ids {
		out = append(out, securityGroupMembership{SecurityGroupID: id, Status: "active"})
	}
	return out
}

// ---- replication groups ----

type replicationGroup struct {
	description string
	cache
	autoFailover bool
	multiAZ      bool
}

func groupNotFound(id string) error {
	return awsproto.Errorf(http.StatusNotFound, "ReplicationGroupNotFoundFault", "ReplicationGroup %s not found.", id)
}

func (g *replicationGroup) member(n int) string { return fmt.Sprintf("%s-%03d", g.id, n) }

type wireGroup struct {
	ReplicationGroupCreateTime time.Time
	ReplicationGroupID         string `xml:"ReplicationGroupId"`
	Description                string
	Status                     string
	ARN                        string
	Engine                     string
	CacheNodeType              string
	ClusterMode                string
	AutomaticFailover          string
	MultiAZ                    string
	MemberClusters             []string        `xml:"MemberClusters>ClusterId"`
	NodeGroups                 []wireNodeGroup `xml:"NodeGroups>NodeGroup"`
	ClusterEnabled             bool
	TransitEncryptionEnabled   bool
	AuthTokenEnabled           bool
	AtRestEncryptionEnabled    bool
}

type wireNodeGroup struct {
	PrimaryEndpoint  *endpoint         `xml:"PrimaryEndpoint,omitempty"`
	ReaderEndpoint   *endpoint         `xml:"ReaderEndpoint,omitempty"`
	NodeGroupID      string            `xml:"NodeGroupId"`
	Status           string            `xml:"Status"`
	NodeGroupMembers []nodeGroupMember `xml:"NodeGroupMembers>NodeGroupMember"`
}

type nodeGroupMember struct {
	CacheClusterID            string `xml:"CacheClusterId"`
	CacheNodeID               string `xml:"CacheNodeId"`
	CurrentRole               string `xml:"CurrentRole,omitempty"`
	PreferredAvailabilityZone string
}

func enabled(b bool) string {
	if b {
		return "enabled"
	}
	return disabled
}

func (g *replicationGroup) wire() wireGroup {
	out := wireGroup{
		ReplicationGroupCreateTime: g.created,
		ReplicationGroupID:         g.id,
		Description:                g.description,
		Status:                     g.status(),
		ARN:                        g.arn,
		Engine:                     g.engine,
		CacheNodeType:              g.nodeType,
		ClusterMode:                disabled,
		AutomaticFailover:          enabled(g.autoFailover),
		MultiAZ:                    enabled(g.multiAZ),
		TransitEncryptionEnabled:   g.tls,
		AuthTokenEnabled:           g.authToken != "",
	}
	ng := wireNodeGroup{NodeGroupID: "0001", Status: out.Status}
	if g.serving() {
		ng.PrimaryEndpoint = address(g.endpoint, 0, g.hosts[0], g.port)
		ng.ReaderEndpoint = address(g.endpoint, 1, g.hosts[1], g.port)
	}
	for n := 1; n <= g.nodes; n++ {
		role := "replica"
		if n == 1 {
			role = "primary"
		}
		out.MemberClusters = append(out.MemberClusters, g.member(n))
		ng.NodeGroupMembers = append(ng.NodeGroupMembers, nodeGroupMember{
			CacheClusterID: g.member(n), CacheNodeID: "0001", CurrentRole: role,
			PreferredAvailabilityZone: g.region + string(rune('a'+(n-1)%3)),
		})
	}
	out.NodeGroups = []wireNodeGroup{ng}
	return out
}

type groupResult struct {
	ReplicationGroup wireGroup
}

func (s *Service) createReplicationGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	regionName := awsproto.Region(r)
	id := r.Form.Get("ReplicationGroupId")
	if err := checkID("ReplicationGroupId", id, 40); err != nil {
		return nil, err
	}
	id = strings.ToLower(id)
	s.prune(r, reg)
	if _, ok := reg.groups[id]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, "ReplicationGroupAlreadyExists",
			"Replication group %s already exists.", id)
	}
	g := &replicationGroup{
		description: r.Form.Get("ReplicationGroupDescription"),
		cache: cache{
			id: id, region: regionName, created: time.Now().UTC().Truncate(time.Millisecond),
			arn:    awsproto.ARN(Name, regionName, "replicationgroup:"+id),
			engine: r.Form.Get("Engine"),
		},
	}
	if g.description == "" {
		return nil, invalidValue("The parameter ReplicationGroupDescription must be provided and must not be blank.")
	}
	if g.engine == "" {
		g.engine = engineRedis
	}
	if err := s.configure(r, reg, &g.cache); err != nil {
		return nil, err
	}
	if err := configureNodes(r, g); err != nil {
		return nil, err
	}
	for n := 1; n <= g.nodes; n++ {
		if taken(reg, g.member(n)) {
			return nil, awsproto.Errorf(http.StatusBadRequest, "CacheClusterAlreadyExists",
				"Cache cluster %s already exists.", g.member(n))
		}
	}
	domain := endpointDomain(regionName)
	g.hosts = []string{"master." + id + "." + domain, "replica." + id + "." + domain}
	ep, st, err := s.engines.Ensure(r.Context(), g.spec())
	if err != nil {
		return nil, engineError(err)
	}
	g.endpoint, g.engineStatus = ep, st
	reg.groups[id] = g
	return groupResult{g.wire()}, nil
}

// configureNodes reads a replication group's nodes and failover settings:
// one node group (cluster mode disabled) of a primary and up to five
// replicas.
func configureNodes(r *http.Request, g *replicationGroup) error {
	if mode := r.Form.Get("ClusterMode"); mode != "" && mode != disabled {
		return invalidCombination("localaws's ElastiCache runs replication groups with cluster mode disabled only.")
	}
	groups, err := intParam(r, "NumNodeGroups", 1)
	if err != nil {
		return err
	}
	if groups != 1 || r.Form.Get("NodeGroupConfiguration.NodeGroupConfiguration.2.ReplicaCount") != "" {
		return invalidCombination("localaws's ElastiCache runs replication groups with cluster mode disabled " +
			"only (one node group).")
	}
	if g.nodes, err = intParam(r, "NumCacheClusters", 0); err != nil {
		return err
	}
	if g.nodes == 0 {
		var replicas int
		if replicas, err = intParam(r, "ReplicasPerNodeGroup", 0); err != nil {
			return err
		}
		g.nodes = replicas + 1
	}
	if g.nodes < 1 || g.nodes > maxNodes {
		return invalidValue("NumCacheClusters must be from 1 to %d.", maxNodes)
	}
	if g.autoFailover, _, err = boolParam(r, "AutomaticFailoverEnabled"); err != nil {
		return err
	}
	if g.multiAZ, _, err = boolParam(r, "MultiAZEnabled"); err != nil {
		return err
	}
	return checkFailover(g)
}

func checkFailover(g *replicationGroup) error {
	if g.autoFailover && g.nodes < 2 {
		return invalidCombination("Automatic failover requires at least one replica: NumCacheClusters must be " +
			"at least 2.")
	}
	if g.multiAZ && !g.autoFailover {
		return invalidCombination("Multi-AZ requires automatic failover.")
	}
	return nil
}

func (s *Service) describeReplicationGroups(r *http.Request) (any, error) {
	reg := s.region(r)
	s.prune(r, reg)
	want := strings.ToLower(r.Form.Get("ReplicationGroupId"))
	out := []wireGroup{}
	for _, id := range sortedKeys(reg.groups) {
		if want != "" && want != id {
			continue
		}
		g := reg.groups[id]
		if !g.deleting {
			s.refresh(r, &g.cache)
		}
		out = append(out, g.wire())
	}
	if want != "" && len(out) == 0 {
		return nil, groupNotFound(want)
	}
	return struct {
		ReplicationGroups []wireGroup `xml:"ReplicationGroups>ReplicationGroup"`
	}{out}, nil
}

// findGroup is the replication group a request names, refreshed.
func (s *Service) findGroup(r *http.Request) (*replicationGroup, error) {
	reg := s.region(r)
	s.prune(r, reg)
	id := strings.ToLower(r.Form.Get("ReplicationGroupId"))
	g, ok := reg.groups[id]
	if !ok {
		return nil, groupNotFound(id)
	}
	s.refresh(r, &g.cache)
	return g, nil
}

func invalidGroupState(g *replicationGroup) error {
	return awsproto.Errorf(http.StatusBadRequest, "InvalidReplicationGroupState",
		"Replication group %s is not in available state (it is %s).", g.id, g.status())
}

func (s *Service) modifyReplicationGroup(r *http.Request) (any, error) {
	g, err := s.findGroup(r)
	if err != nil {
		return nil, err
	}
	if err := refuseModify(r, g); err != nil {
		return nil, err
	}
	if g.status() != statusAvailable {
		return nil, invalidGroupState(g)
	}
	changed := *g
	changed.securityGroups = append([]string(nil), g.securityGroups...)
	if d := r.Form.Get("ReplicationGroupDescription"); d != "" {
		changed.description = d
	}
	if t := r.Form.Get("CacheNodeType"); t != "" {
		changed.nodeType = t
	}
	if ids := list(r, "SecurityGroupIds", "SecurityGroupId"); len(ids) > 0 {
		changed.securityGroups = ids
	}
	if v, ok, err := boolParam(r, "AutomaticFailoverEnabled"); err != nil {
		return nil, err
	} else if ok {
		changed.autoFailover = v
	}
	if v, ok, err := boolParam(r, "MultiAZEnabled"); err != nil {
		return nil, err
	} else if ok {
		changed.multiAZ = v
	}
	if err := checkFailover(&changed); err != nil {
		return nil, err
	}
	if token := r.Form.Get("AuthToken"); token != "" {
		if strategy := r.Form.Get("AuthTokenUpdateStrategy"); strategy != "" && strategy != "SET" && strategy != "ROTATE" {
			return nil, invalidCombination("localaws's ElastiCache sets and rotates AUTH tokens; it does not delete them.")
		}
		if err := checkAuthToken(token, g.tls); err != nil {
			return nil, err
		}
		changed.authToken = token
		ep, st, err := s.engines.Ensure(r.Context(), changed.spec())
		if err != nil {
			return nil, engineError(err)
		}
		changed.endpoint, changed.engineStatus = ep, st
	}
	*g = changed
	return groupResult{g.wire()}, nil
}

// refuseModify refuses the changes localaws's ElastiCache does not make.
func refuseModify(r *http.Request, g *replicationGroup) error {
	if v := r.Form.Get("EngineVersion"); v != "" && v != g.version.version {
		return invalidCombination("localaws's ElastiCache does not change a replication group's engine version.")
	}
	if e := r.Form.Get("Engine"); e != "" && e != g.engine {
		return invalidCombination("localaws's ElastiCache does not change a replication group's engine.")
	}
	if v, ok, err := boolParam(r, "TransitEncryptionEnabled"); err != nil {
		return err
	} else if ok && v != g.tls {
		return invalidCombination("localaws's ElastiCache does not change encryption in transit.")
	}
	if mode := r.Form.Get("ClusterMode"); mode != "" && mode != disabled {
		return invalidCombination("localaws's ElastiCache runs replication groups with cluster mode disabled only.")
	}
	if r.Form.Get("UserGroupIdsToAdd.member.1") != "" || r.Form.Get("CacheParameterGroupName") != "" {
		return invalidCombination("localaws's ElastiCache has no user groups or parameter groups.")
	}
	return nil
}

func (s *Service) deleteReplicationGroup(r *http.Request) (any, error) {
	g, err := s.findGroup(r)
	if err != nil {
		return nil, err
	}
	if r.Form.Get("FinalSnapshotIdentifier") != "" {
		return nil, invalidCombination("localaws's ElastiCache takes no snapshots.")
	}
	if retain, _, err := boolParam(r, "RetainPrimaryCluster"); err != nil {
		return nil, err
	} else if retain {
		return nil, invalidCombination("localaws's ElastiCache does not keep a replication group's primary cluster.")
	}
	if g.deleting {
		return nil, invalidGroupState(g)
	}
	if err := s.engines.Delete(r.Context(), g.ref()); err != nil {
		return nil, engineError(err)
	}
	g.deleting = true
	return groupResult{g.wire()}, nil
}

// ---- cache clusters ----

type cacheCluster struct {
	cache
}

func clusterNotFound(id string) error {
	return awsproto.Errorf(http.StatusNotFound, "CacheClusterNotFound", "CacheCluster %s not found.", id)
}

type wireCluster struct {
	CacheClusterCreateTime    time.Time
	CacheClusterID            string `xml:"CacheClusterId"`
	CacheClusterStatus        string
	CacheNodeType             string
	Engine                    string
	EngineVersion             string
	PreferredAvailabilityZone string
	CacheSubnetGroupName      string `xml:",omitempty"`
	ReplicationGroupID        string `xml:"ReplicationGroupId,omitempty"`
	ARN                       string
	CacheNodes                []cacheNode               `xml:"CacheNodes>CacheNode"`
	SecurityGroups            []securityGroupMembership `xml:"SecurityGroups>member"`
	NumCacheNodes             int
	AuthTokenEnabled          bool
	TransitEncryptionEnabled  bool
}

type cacheNode struct {
	CacheNodeCreateTime      time.Time
	Endpoint                 *endpoint `xml:"Endpoint,omitempty"`
	CacheNodeID              string    `xml:"CacheNodeId"`
	CacheNodeStatus          string
	ParameterGroupStatus     string
	CustomerAvailabilityZone string
}

// wireCluster is a cache cluster as the wire has it; a replication group's
// members are reported from the group, each reached through its role's
// endpoint.
func wireOf(c *cache, id, groupID string, ep *endpoint, showNodes bool) wireCluster {
	out := wireCluster{
		CacheClusterCreateTime: c.created, CacheClusterID: id, CacheClusterStatus: c.status(),
		CacheNodeType: c.nodeType, Engine: c.engine, EngineVersion: c.version.version,
		PreferredAvailabilityZone: c.region + "a", CacheSubnetGroupName: c.subnetGroup,
		ReplicationGroupID: groupID, ARN: awsproto.ARN(Name, c.region, "cluster:"+id),
		SecurityGroups: memberships(c.securityGroups), NumCacheNodes: 1,
		AuthTokenEnabled: c.authToken != "", TransitEncryptionEnabled: c.tls,
	}
	if showNodes {
		node := cacheNode{
			CacheNodeCreateTime: c.created, CacheNodeID: "0001", CacheNodeStatus: out.CacheClusterStatus,
			ParameterGroupStatus: "in-sync", CustomerAvailabilityZone: out.PreferredAvailabilityZone,
		}
		if c.serving() {
			node.Endpoint = ep
		}
		out.CacheNodes = []cacheNode{node}
	}
	return out
}

func (c *cacheCluster) wire(showNodes bool) wireCluster {
	return wireOf(&c.cache, c.id, "", address(c.endpoint, 0, c.hosts[0], c.port), showNodes)
}

type clusterResult struct {
	CacheCluster wireCluster
}

func (s *Service) createCacheCluster(r *http.Request) (any, error) {
	reg := s.region(r)
	regionName := awsproto.Region(r)
	id := r.Form.Get("CacheClusterId")
	if err := checkID("CacheClusterId", id, 50); err != nil {
		return nil, err
	}
	id = strings.ToLower(id)
	s.prune(r, reg)
	if taken(reg, id) {
		return nil, awsproto.Errorf(http.StatusBadRequest, "CacheClusterAlreadyExists",
			"Cache cluster %s already exists.", id)
	}
	if r.Form.Get("ReplicationGroupId") != "" {
		return nil, invalidCombination("localaws's ElastiCache does not add cache clusters to replication groups.")
	}
	c := &cacheCluster{cache: cache{
		id: id, region: regionName, created: time.Now().UTC().Truncate(time.Millisecond),
		arn: awsproto.ARN(Name, regionName, "cluster:"+id), engine: r.Form.Get("Engine"), nodes: 1,
	}}
	switch c.engine {
	case engineRedis:
	case "":
		return nil, invalidValue("localaws's ElastiCache runs Redis OSS cache clusters: pass Engine redis.")
	case engineValkey:
		return nil, invalidCombination("Valkey runs in replication groups: use CreateReplicationGroup.")
	default:
		if _, err := resolveVersion(c.engine, ""); err != nil {
			return nil, err
		}
	}
	if n, err := intParam(r, "NumCacheNodes", 1); err != nil {
		return nil, err
	} else if n != 1 {
		return nil, invalidValue("Cluster mode disabled Redis OSS cache clusters have one node: NumCacheNodes must be 1.")
	}
	if err := s.configure(r, reg, &c.cache); err != nil {
		return nil, err
	}
	c.hosts = []string{id + "." + strings.Replace(endpointDomain(regionName), ".", ".0001.", 1)}
	ep, st, err := s.engines.Ensure(r.Context(), c.spec())
	if err != nil {
		return nil, engineError(err)
	}
	c.endpoint, c.engineStatus = ep, st
	reg.clusters[id] = c
	return clusterResult{c.wire(false)}, nil
}

func (s *Service) describeCacheClusters(r *http.Request) (any, error) {
	reg := s.region(r)
	s.prune(r, reg)
	want := strings.ToLower(r.Form.Get("CacheClusterId"))
	showNodes, _, err := boolParam(r, "ShowCacheNodeInfo")
	if err != nil {
		return nil, err
	}
	standaloneOnly, _, err := boolParam(r, "ShowCacheClustersNotInReplicationGroups")
	if err != nil {
		return nil, err
	}
	byID := map[string]wireCluster{}
	for id, c := range reg.clusters {
		if want == "" || want == id {
			if !c.deleting {
				s.refresh(r, &c.cache)
			}
			byID[id] = c.wire(showNodes)
		}
	}
	if !standaloneOnly {
		for _, g := range reg.groups {
			s.addMembers(r, g, want, showNodes, byID)
		}
	}
	if want != "" && len(byID) == 0 {
		return nil, clusterNotFound(want)
	}
	out := make([]wireCluster, 0, len(byID))
	for _, id := range sortedKeys(byID) {
		out = append(out, byID[id])
	}
	return struct {
		CacheClusters []wireCluster `xml:"CacheClusters>CacheCluster"`
	}{out}, nil
}

// addMembers adds a replication group's member clusters (the one want
// names, or all) to byID, each reached through its role's endpoint.
func (s *Service) addMembers(r *http.Request, g *replicationGroup, want string, showNodes bool,
	byID map[string]wireCluster,
) {
	if !g.deleting {
		s.refresh(r, &g.cache)
	}
	for n := 1; n <= g.nodes; n++ {
		id := g.member(n)
		if want != "" && want != id {
			continue
		}
		role := 1
		if n == 1 {
			role = 0
		}
		byID[id] = wireOf(&g.cache, id, g.id, address(g.endpoint, role, g.hosts[role], g.port), showNodes)
	}
}

func (s *Service) deleteCacheCluster(r *http.Request) (any, error) {
	reg := s.region(r)
	s.prune(r, reg)
	id := strings.ToLower(r.Form.Get("CacheClusterId"))
	c, ok := reg.clusters[id]
	if !ok {
		if taken(reg, id) {
			return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidCacheClusterState",
				"Cache cluster %s is a member of a replication group: delete the replication group.", id)
		}
		return nil, clusterNotFound(id)
	}
	if r.Form.Get("FinalSnapshotIdentifier") != "" {
		return nil, invalidCombination("localaws's ElastiCache takes no snapshots.")
	}
	if c.deleting {
		return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidCacheClusterState",
			"Cache cluster %s is being deleted.", id)
	}
	if err := s.engines.Delete(r.Context(), c.ref()); err != nil {
		return nil, engineError(err)
	}
	c.deleting = true
	return clusterResult{c.wire(false)}, nil
}
