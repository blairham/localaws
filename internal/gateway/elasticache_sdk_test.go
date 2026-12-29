// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	ectypes "github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

func describeGroup(t *testing.T, c *elasticache.Client, id string) ectypes.ReplicationGroup {
	t.Helper()
	out := must(c.DescribeReplicationGroups(ctx, &elasticache.DescribeReplicationGroupsInput{
		ReplicationGroupId: aws.String(id),
	}))(t)
	if len(out.ReplicationGroups) != 1 {
		t.Fatalf("DescribeReplicationGroups(%s) = %d groups", id, len(out.ReplicationGroups))
	}
	return out.ReplicationGroups[0]
}

func TestElastiCacheWithoutEngines(t *testing.T) {
	cfg, _ := setup(t)
	c := elasticache.NewFromConfig(cfg)
	if out := must(
		c.DescribeReplicationGroups(ctx, &elasticache.DescribeReplicationGroupsInput{}),
	)(
		t,
	); len(
		out.ReplicationGroups,
	) != 0 {
		t.Fatalf("groups = %+v", out.ReplicationGroups)
	}
	_, err := c.CreateReplicationGroup(ctx, &elasticache.CreateReplicationGroupInput{
		ReplicationGroupId: aws.String("cache"), ReplicationGroupDescription: aws.String("cache"),
		Engine: aws.String("valkey"),
	})
	wantCode(t, err, "InvalidParameterCombination")
	if !strings.Contains(err.Error(), "Kubernetes") {
		t.Errorf("the error does not say how to get engines: %v", err)
	}
}

func TestElastiCacheEngineVersions(t *testing.T) {
	cfg, _ := setup(t)
	c := elasticache.NewFromConfig(cfg)
	all := must(c.DescribeCacheEngineVersions(ctx, &elasticache.DescribeCacheEngineVersionsInput{}))(t)
	seen := map[string]bool{}
	for _, v := range all.CacheEngineVersions {
		seen[aws.ToString(v.Engine)] = true
	}
	if !seen["valkey"] || !seen["redis"] || len(seen) != 2 {
		t.Fatalf("engines = %v", seen)
	}
	v := must(c.DescribeCacheEngineVersions(ctx, &elasticache.DescribeCacheEngineVersionsInput{
		Engine: aws.String("redis"), EngineVersion: aws.String("7.1"),
	}))(t)
	if len(v.CacheEngineVersions) != 1 || aws.ToString(v.CacheEngineVersions[0].CacheParameterGroupFamily) != "redis7" {
		t.Fatalf("redis 7.1 = %+v", v.CacheEngineVersions)
	}
	if m := must(c.DescribeCacheEngineVersions(ctx, &elasticache.DescribeCacheEngineVersionsInput{
		Engine: aws.String("memcached"),
	}))(t); len(m.CacheEngineVersions) != 0 {
		t.Fatalf("memcached = %+v", m.CacheEngineVersions)
	}
}

// A replication group is its engine: creating until it serves, then
// available at master. and replica. endpoints with the engine's port.
func TestElastiCacheReplicationGroupLifecycle(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	c := elasticache.NewFromConfig(cfg)
	must(c.CreateCacheSubnetGroup(ctx, &elasticache.CreateCacheSubnetGroupInput{
		CacheSubnetGroupName: aws.String("cache-subnets"), CacheSubnetGroupDescription: aws.String("cache"),
		SubnetIds: []string{"subnet-1", "subnet-2"},
	}))(t)
	g := must(c.CreateReplicationGroup(ctx, &elasticache.CreateReplicationGroupInput{
		ReplicationGroupId: aws.String("Sessions"), ReplicationGroupDescription: aws.String("sessions"),
		Engine: aws.String("valkey"), EngineVersion: aws.String("8.0"), NumCacheClusters: aws.Int32(2),
		AutomaticFailoverEnabled: aws.Bool(true), TransitEncryptionEnabled: aws.Bool(true),
		AuthToken: aws.String("a-token-of-sixteen-chars"), CacheSubnetGroupName: aws.String("cache-subnets"),
		Tags: []ectypes.Tag{{Key: aws.String("team"), Value: aws.String("web")}},
	}))(t).ReplicationGroup
	if aws.ToString(g.ReplicationGroupId) != "sessions" || aws.ToString(g.Status) != "creating" ||
		len(g.MemberClusters) != 2 || g.MemberClusters[1] != "sessions-002" ||
		g.NodeGroups[0].PrimaryEndpoint != nil || !aws.ToBool(g.AuthTokenEnabled) ||
		!aws.ToBool(g.TransitEncryptionEnabled) || g.AutomaticFailover != ectypes.AutomaticFailoverStatusEnabled ||
		aws.ToString(g.ARN) != "arn:aws:elasticache:us-east-1:000000000000:replicationgroup:sessions" {
		t.Fatalf("created = %+v", g)
	}
	ref := engines.Ref{Service: "elasticache", Region: "us-east-1", ID: "sessions"}
	spec, ok := fake.Spec(ref)
	if !ok || spec.Kind != engines.Valkey || spec.Version != "8.0" || spec.Nodes != 2 || !spec.TLS ||
		spec.AuthToken != "a-token-of-sixteen-chars" || spec.Port != 6379 || len(spec.Hosts) != 2 {
		t.Fatalf("engine spec = %+v", spec)
	}

	fake.Available()
	described := describeGroup(t, c, "sessions")
	g = &described
	ng := g.NodeGroups[0]
	primary := regexp.MustCompile(`^master\.sessions\.[a-z][a-z0-9]{5}\.use1\.cache\.amazonaws\.com$`)
	if aws.ToString(g.Status) != "available" || ng.PrimaryEndpoint == nil ||
		!primary.MatchString(aws.ToString(ng.PrimaryEndpoint.Address)) ||
		aws.ToInt32(ng.PrimaryEndpoint.Port) != 6379 ||
		!strings.HasPrefix(aws.ToString(ng.ReaderEndpoint.Address), "replica.sessions.") ||
		spec.Hosts[0] != aws.ToString(ng.PrimaryEndpoint.Address) || len(ng.NodeGroupMembers) != 2 {
		t.Fatalf("available = %+v %+v", g, ng)
	}

	clusters := must(
		c.DescribeCacheClusters(ctx, &elasticache.DescribeCacheClustersInput{ShowCacheNodeInfo: aws.Bool(true)}),
	)(
		t,
	)
	if len(clusters.CacheClusters) != 2 || aws.ToString(clusters.CacheClusters[0].ReplicationGroupId) != "sessions" ||
		aws.ToString(clusters.CacheClusters[0].CacheNodes[0].Endpoint.Address) != aws.ToString(ng.PrimaryEndpoint.Address) {
		t.Fatalf("member clusters = %+v", clusters.CacheClusters)
	}
	_, err := c.DeleteCacheCluster(ctx, &elasticache.DeleteCacheClusterInput{CacheClusterId: aws.String("sessions-001")})
	wantCode(t, err, "InvalidCacheClusterState")

	_, err = c.CreateReplicationGroup(ctx, &elasticache.CreateReplicationGroupInput{
		ReplicationGroupId: aws.String("sessions"), ReplicationGroupDescription: aws.String("again"),
	})
	wantCode(t, err, "ReplicationGroupAlreadyExists")

	// A new AUTH token goes to the engine.
	must(c.ModifyReplicationGroup(ctx, &elasticache.ModifyReplicationGroupInput{
		ReplicationGroupId: aws.String("sessions"), AuthToken: aws.String("another-token-of-chars"),
		AuthTokenUpdateStrategy: ectypes.AuthTokenUpdateStrategyTypeRotate, ApplyImmediately: aws.Bool(true),
		ReplicationGroupDescription: aws.String("user sessions"),
	}))(t)
	if spec, _ := fake.Spec(ref); spec.AuthToken != "another-token-of-chars" {
		t.Fatalf("the engine kept token %q", spec.AuthToken)
	}
	if g := describeGroup(t, c, "sessions"); aws.ToString(g.Description) != "user sessions" {
		t.Fatalf("description = %s", aws.ToString(g.Description))
	}
	_, err = c.ModifyReplicationGroup(ctx, &elasticache.ModifyReplicationGroupInput{
		ReplicationGroupId: aws.String("sessions"), EngineVersion: aws.String("8.1"),
	})
	wantCode(t, err, "InvalidParameterCombination")

	tags := must(c.ListTagsForResource(ctx, &elasticache.ListTagsForResourceInput{ResourceName: g.ARN}))(t)
	if len(tags.TagList) != 1 || aws.ToString(tags.TagList[0].Key) != "team" {
		t.Fatalf("tags = %+v", tags.TagList)
	}
	added := must(c.AddTagsToResource(ctx, &elasticache.AddTagsToResourceInput{
		ResourceName: g.ARN, Tags: []ectypes.Tag{{Key: aws.String("env"), Value: aws.String("dev")}},
	}))(t)
	if len(added.TagList) != 2 {
		t.Fatalf("tags after adding = %+v", added.TagList)
	}
	removed := must(c.RemoveTagsFromResource(ctx, &elasticache.RemoveTagsFromResourceInput{
		ResourceName: g.ARN, TagKeys: []string{"team"},
	}))(t)
	if len(removed.TagList) != 1 {
		t.Fatalf("tags after removing = %+v", removed.TagList)
	}
	_, err = c.ListTagsForResource(ctx, &elasticache.ListTagsForResourceInput{ResourceName: aws.String("nope")})
	wantCode(t, err, "InvalidARN")

	_, err = c.DeleteCacheSubnetGroup(
		ctx,
		&elasticache.DeleteCacheSubnetGroupInput{CacheSubnetGroupName: aws.String("cache-subnets")},
	)
	wantCode(t, err, "CacheSubnetGroupInUse")
	del := must(
		c.DeleteReplicationGroup(ctx, &elasticache.DeleteReplicationGroupInput{ReplicationGroupId: aws.String("sessions")}),
	)(
		t,
	)
	if aws.ToString(del.ReplicationGroup.Status) != "deleting" {
		t.Fatalf("deleting = %s", aws.ToString(del.ReplicationGroup.Status))
	}
	fake.Available()
	_, err = c.DescribeReplicationGroups(
		ctx,
		&elasticache.DescribeReplicationGroupsInput{ReplicationGroupId: aws.String("sessions")},
	)
	wantCode(t, err, "ReplicationGroupNotFoundFault")
	must(
		c.DeleteCacheSubnetGroup(
			ctx,
			&elasticache.DeleteCacheSubnetGroupInput{CacheSubnetGroupName: aws.String("cache-subnets")},
		),
	)(
		t,
	)
}

func TestElastiCacheCacheCluster(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	fake.Host, fake.BasePort = "127.0.0.1", 50000
	c := elasticache.NewFromConfig(cfg)
	cc := must(c.CreateCacheCluster(ctx, &elasticache.CreateCacheClusterInput{
		CacheClusterId: aws.String("one"), Engine: aws.String("redis"), EngineVersion: aws.String("7.1"),
		CacheNodeType: aws.String("cache.t4g.micro"), NumCacheNodes: aws.Int32(1),
	}))(t).CacheCluster
	if aws.ToString(cc.CacheClusterStatus) != "creating" || aws.ToString(cc.EngineVersion) != "7.1" {
		t.Fatalf("created = %+v", cc)
	}
	spec, _ := fake.Spec(engines.Ref{Service: "elasticache", Region: "us-east-1", ID: "one"})
	if !regexp.MustCompile(`^one\.[a-z][a-z0-9]{5}\.0001\.use1\.cache\.amazonaws\.com$`).MatchString(spec.Hosts[0]) {
		t.Fatalf("hosts = %v", spec.Hosts)
	}
	fake.Available()
	out := must(c.DescribeCacheClusters(ctx, &elasticache.DescribeCacheClustersInput{
		CacheClusterId: aws.String("one"), ShowCacheNodeInfo: aws.Bool(true),
	}))(t)
	node := out.CacheClusters[0].CacheNodes[0]
	if aws.ToString(out.CacheClusters[0].CacheClusterStatus) != "available" ||
		aws.ToString(node.Endpoint.Address) != "127.0.0.1" || aws.ToInt32(node.Endpoint.Port) != 50000 {
		t.Fatalf("available = %+v %+v", out.CacheClusters[0], node.Endpoint)
	}
	_, err := c.CreateCacheCluster(ctx, &elasticache.CreateCacheClusterInput{
		CacheClusterId: aws.String("one"), Engine: aws.String("redis"),
	})
	wantCode(t, err, "CacheClusterAlreadyExists")
	must(c.DeleteCacheCluster(ctx, &elasticache.DeleteCacheClusterInput{CacheClusterId: aws.String("one")}))(t)
	fake.Available()
	_, err = c.DescribeCacheClusters(ctx, &elasticache.DescribeCacheClustersInput{CacheClusterId: aws.String("one")})
	wantCode(t, err, "CacheClusterNotFound")
}

func TestElastiCacheValidation(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	c := elasticache.NewFromConfig(cfg)
	for _, tc := range []struct {
		mod  func(*elasticache.CreateReplicationGroupInput)
		name string
		code string
	}{
		{func(in *elasticache.CreateReplicationGroupInput) { in.ReplicationGroupId = aws.String("1x") }, "id", "InvalidParameterValue"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.ReplicationGroupDescription = aws.String("") }, "description", "InvalidParameterValue"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.Engine = aws.String("memcached") }, "memcached", "InvalidParameterValue"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.EngineVersion = aws.String("3.2") }, "version", "InvalidParameterCombination"},
		{func(in *elasticache.CreateReplicationGroupInput) {
			in.AuthToken = aws.String("a-token-of-sixteen-chars")
		}, "token without tls", "InvalidParameterCombination"},
		{func(in *elasticache.CreateReplicationGroupInput) {
			in.TransitEncryptionEnabled = aws.Bool(true)
			in.AuthToken = aws.String("short")
		}, "short token", "InvalidParameterValue"},
		{func(in *elasticache.CreateReplicationGroupInput) {
			in.Engine = aws.String("redis")
			in.EngineVersion = aws.String("5.0.6")
			in.TransitEncryptionEnabled = aws.Bool(true)
		}, "tls on 5.0.6", "InvalidParameterCombination"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.AutomaticFailoverEnabled = aws.Bool(true) }, "failover alone", "InvalidParameterCombination"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.NumCacheClusters = aws.Int32(7) }, "too many nodes", "InvalidParameterValue"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.ClusterMode = ectypes.ClusterModeEnabled }, "cluster mode", "InvalidParameterCombination"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.NumNodeGroups = aws.Int32(2) }, "node groups", "InvalidParameterCombination"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.UserGroupIds = []string{"ug"} }, "user groups", "InvalidParameterCombination"},
		{func(in *elasticache.CreateReplicationGroupInput) { in.CacheSubnetGroupName = aws.String("nope") }, "subnet group", "CacheSubnetGroupNotFoundFault"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &elasticache.CreateReplicationGroupInput{
				ReplicationGroupId: aws.String("g1"), ReplicationGroupDescription: aws.String("g1"),
				Engine: aws.String("valkey"),
			}
			tc.mod(in)
			_, err := c.CreateReplicationGroup(ctx, in)
			wantCode(t, err, tc.code)
		})
	}
	_, err := c.CreateCacheCluster(ctx, &elasticache.CreateCacheClusterInput{
		CacheClusterId: aws.String("c1"), Engine: aws.String("redis"), NumCacheNodes: aws.Int32(2),
	})
	wantCode(t, err, "InvalidParameterValue")
	if calls := fake.Calls(false); len(calls) != 0 {
		t.Fatalf("refused creates reached the engine: %+v", calls)
	}
	_, err = c.DescribeServerlessCaches(ctx, &elasticache.DescribeServerlessCachesInput{})
	wantCode(t, err, "InvalidAction")
}

func TestElastiCacheDisableDeletesEngines(t *testing.T) {
	cfg, fake, gw := setupEngines(t)
	c := elasticache.NewFromConfig(cfg)
	must(c.CreateReplicationGroup(ctx, &elasticache.CreateReplicationGroupInput{
		ReplicationGroupId: aws.String("g1"), ReplicationGroupDescription: aws.String("g1"),
	}))(t)
	must(c.CreateCacheCluster(ctx, &elasticache.CreateCacheClusterInput{
		CacheClusterId: aws.String("c1"), Engine: aws.String("redis"),
	}))(t)
	if n := len(fake.Running()); n != 2 {
		t.Fatalf("running = %d", n)
	}
	if err := gw.Disable("elasticache"); err != nil {
		t.Fatal(err)
	}
	if r := fake.Running(); len(r) != 0 {
		t.Fatalf("disable left %v running", r)
	}
}
