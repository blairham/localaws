// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// setupEngines is setup with the data services' engines on a fake driver.
func setupEngines(t *testing.T) (aws.Config, *engines.Fake, *gateway.Gateway) {
	t.Helper()
	fake := engines.NewFake()
	gw := gateway.New(nil, "test", slog.New(slog.DiscardHandler), gateway.WithEngines(fake))
	cfg, _ := setupGateway(t, gw)
	return cfg, fake, gw
}

func createPostgres(
	t *testing.T,
	c *rds.Client,
	id string,
	mod ...func(*rds.CreateDBInstanceInput),
) *rdstypes.DBInstance {
	t.Helper()
	in := &rds.CreateDBInstanceInput{
		DBInstanceIdentifier: aws.String(id),
		DBInstanceClass:      aws.String("db.t3.micro"),
		Engine:               aws.String("postgres"),
		EngineVersion:        aws.String("16"),
		MasterUsername:       aws.String("app"),
		MasterUserPassword:   aws.String("s3cret-pass"),
		DBName:               aws.String("orders"),
	}
	for _, m := range mod {
		m(in)
	}
	return must(c.CreateDBInstance(ctx, in))(t).DBInstance
}

func describeInstance(t *testing.T, c *rds.Client, id string) rdstypes.DBInstance {
	t.Helper()
	out := must(c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String(id)}))(t)
	if len(out.DBInstances) != 1 {
		t.Fatalf("DescribeDBInstances(%s) = %d instances", id, len(out.DBInstances))
	}
	return out.DBInstances[0]
}

// Without a driver the control plane answers, and creating an instance
// says what is missing.
func TestRDSWithoutEngines(t *testing.T) {
	cfg, _ := setup(t)
	c := rds.NewFromConfig(cfg)
	if out := must(c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{}))(t); len(out.DBInstances) != 0 {
		t.Fatalf("instances = %+v", out.DBInstances)
	}
	_, err := c.CreateDBInstance(ctx, &rds.CreateDBInstanceInput{
		DBInstanceIdentifier: aws.String("db1"), DBInstanceClass: aws.String("db.t3.micro"),
		Engine: aws.String("mysql"), MasterUsername: aws.String("admin"), MasterUserPassword: aws.String("password1"),
	})
	wantCode(t, err, "InvalidParameterCombination")
	if !strings.Contains(err.Error(), "Kubernetes") || !strings.Contains(err.Error(), "engines=true") {
		t.Errorf("the error does not say how to get engines: %v", err)
	}
	if out := must(c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{}))(t); len(out.DBInstances) != 0 {
		t.Fatalf("a refused instance was kept: %+v", out.DBInstances)
	}
}

func TestRDSEngineVersions(t *testing.T) {
	cfg, _ := setup(t)
	c := rds.NewFromConfig(cfg)
	all := must(c.DescribeDBEngineVersions(ctx, &rds.DescribeDBEngineVersionsInput{}))(t)
	engines := map[string]bool{}
	for _, v := range all.DBEngineVersions {
		engines[aws.ToString(v.Engine)] = true
	}
	if !engines["postgres"] || !engines["mysql"] || len(engines) != 2 {
		t.Fatalf("engines = %v", engines)
	}
	pg := must(c.DescribeDBEngineVersions(ctx, &rds.DescribeDBEngineVersionsInput{
		Engine: aws.String("postgres"), EngineVersion: aws.String("16"),
	}))(t)
	if len(pg.DBEngineVersions) != 1 || aws.ToString(pg.DBEngineVersions[0].DBParameterGroupFamily) != "postgres16" {
		t.Fatalf("postgres 16 = %+v", pg.DBEngineVersions)
	}
	def := must(c.DescribeDBEngineVersions(ctx, &rds.DescribeDBEngineVersionsInput{
		Engine: aws.String("mysql"), DefaultOnly: aws.Bool(true),
	}))(t)
	if len(def.DBEngineVersions) != 1 || !strings.HasPrefix(aws.ToString(def.DBEngineVersions[0].EngineVersion), "8.4.") {
		t.Fatalf("mysql default = %+v", def.DBEngineVersions)
	}
	none := must(c.DescribeDBEngineVersions(ctx, &rds.DescribeDBEngineVersionsInput{
		Engine: aws.String("aurora-postgresql"),
	}))(t)
	if len(none.DBEngineVersions) != 0 {
		t.Fatalf("aurora = %+v", none.DBEngineVersions)
	}
}

// An instance is its engine: creating until the engine serves, then
// available at an AWS-shaped endpoint with the engine's port.
func TestRDSInstanceLifecycle(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	c := rds.NewFromConfig(cfg)
	db := createPostgres(t, c, "Orders-DB")
	if aws.ToString(db.DBInstanceIdentifier) != "orders-db" || aws.ToString(db.DBInstanceStatus) != "creating" ||
		db.Endpoint != nil || aws.ToString(db.EngineVersion) != "16.9" ||
		aws.ToString(db.DBInstanceArn) != "arn:aws:rds:us-east-1:000000000000:db:orders-db" ||
		!strings.HasPrefix(aws.ToString(db.DbiResourceId), "db-") ||
		aws.ToString(db.DBParameterGroups[0].DBParameterGroupName) != "default.postgres16" {
		t.Fatalf("created = %+v", db)
	}
	ref := engines.Ref{Service: "rds", Region: "us-east-1", ID: "orders-db"}
	spec, ok := fake.Spec(ref)
	if !ok || spec.Kind != engines.Postgres || spec.Version != "16.9" || spec.Username != "app" ||
		spec.Password != "s3cret-pass" || spec.Database != "orders" || spec.Port != 5432 || spec.StorageGiB != 20 {
		t.Fatalf("engine spec = %+v", spec)
	}
	if got := describeInstance(t, c, "orders-db"); aws.ToString(got.DBInstanceStatus) != "creating" {
		t.Fatalf("status before the engine serves = %s", aws.ToString(got.DBInstanceStatus))
	}

	fake.Available()
	got := describeInstance(t, c, "orders-db")
	host := regexp.MustCompile(`^orders-db\.[a-z][a-z0-9]{11}\.us-east-1\.rds\.amazonaws\.com$`)
	if aws.ToString(got.DBInstanceStatus) != "available" || got.Endpoint == nil ||
		!host.MatchString(aws.ToString(got.Endpoint.Address)) || aws.ToInt32(got.Endpoint.Port) != 5432 ||
		spec.Hosts[0] != aws.ToString(got.Endpoint.Address) {
		t.Fatalf("available = %+v %+v", got, got.Endpoint)
	}

	_, err := c.CreateDBInstance(ctx, &rds.CreateDBInstanceInput{
		DBInstanceIdentifier: aws.String("orders-db"), DBInstanceClass: aws.String("db.t3.micro"),
		Engine: aws.String("postgres"), MasterUsername: aws.String("app"), MasterUserPassword: aws.String("password1"),
	})
	wantCode(t, err, "DBInstanceAlreadyExists")

	// A new master password goes to the engine.
	must(c.ModifyDBInstance(ctx, &rds.ModifyDBInstanceInput{
		DBInstanceIdentifier: aws.String("orders-db"), MasterUserPassword: aws.String("an0ther-pass"),
		DeletionProtection: aws.Bool(true), ApplyImmediately: aws.Bool(true),
	}))(t)
	if spec, _ := fake.Spec(ref); spec.Password != "an0ther-pass" {
		t.Fatalf("the engine kept password %q", spec.Password)
	}
	_, err = c.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{
		DBInstanceIdentifier: aws.String("orders-db"), SkipFinalSnapshot: aws.Bool(true),
	})
	wantCode(t, err, "InvalidParameterCombination")
	must(c.ModifyDBInstance(ctx, &rds.ModifyDBInstanceInput{
		DBInstanceIdentifier: aws.String("orders-db"), DeletionProtection: aws.Bool(false),
	}))(t)

	reboot := must(c.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String("orders-db")}))(t)
	if aws.ToString(reboot.DBInstance.DBInstanceStatus) != "rebooting" {
		t.Fatalf("rebooting = %s", aws.ToString(reboot.DBInstance.DBInstanceStatus))
	}
	_, err = c.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String("orders-db")})
	wantCode(t, err, "InvalidDBInstanceState")
	fake.Available()

	arn := got.DBInstanceArn
	must(c.AddTagsToResource(ctx, &rds.AddTagsToResourceInput{
		ResourceName: arn, Tags: []rdstypes.Tag{{Key: aws.String("team"), Value: aws.String("data")}},
	}))(t)
	tags := must(c.ListTagsForResource(ctx, &rds.ListTagsForResourceInput{ResourceName: arn}))(t)
	if len(tags.TagList) != 1 || aws.ToString(tags.TagList[0].Value) != "data" {
		t.Fatalf("tags = %+v", tags.TagList)
	}
	must(c.RemoveTagsFromResource(ctx, &rds.RemoveTagsFromResourceInput{ResourceName: arn, TagKeys: []string{"team"}}))(t)
	if tags := must(
		c.ListTagsForResource(ctx, &rds.ListTagsForResourceInput{ResourceName: arn}),
	)(
		t,
	); len(
		tags.TagList,
	) != 0 {
		t.Fatalf("tags after removing = %+v", tags.TagList)
	}

	_, err = c.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{DBInstanceIdentifier: aws.String("orders-db")})
	wantCode(t, err, "InvalidParameterCombination")
	del := must(c.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{
		DBInstanceIdentifier: aws.String("orders-db"), SkipFinalSnapshot: aws.Bool(true),
	}))(t)
	if aws.ToString(del.DBInstance.DBInstanceStatus) != "deleting" {
		t.Fatalf("deleting = %s", aws.ToString(del.DBInstance.DBInstanceStatus))
	}
	if got := describeInstance(t, c, "orders-db"); aws.ToString(got.DBInstanceStatus) != "deleting" {
		t.Fatalf("status while the engine stops = %s", aws.ToString(got.DBInstanceStatus))
	}
	fake.Available() // the engine is gone
	_, err = c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String("orders-db")})
	wantCode(t, err, "DBInstanceNotFound")
}

func TestRDSValidation(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	c := rds.NewFromConfig(cfg)
	for _, tc := range []struct {
		mod  func(*rds.CreateDBInstanceInput)
		name string
		code string
	}{
		{func(in *rds.CreateDBInstanceInput) { in.DBInstanceIdentifier = aws.String("1db") }, "leading digit", "InvalidParameterValue"},
		{func(in *rds.CreateDBInstanceInput) { in.DBInstanceIdentifier = aws.String("a--b") }, "double hyphen", "InvalidParameterValue"},
		{func(in *rds.CreateDBInstanceInput) { in.DBInstanceIdentifier = aws.String("ab-") }, "trailing hyphen", "InvalidParameterValue"},
		{func(in *rds.CreateDBInstanceInput) { in.Engine = aws.String("oracle-ee") }, "engine", "InvalidParameterValue"},
		{func(in *rds.CreateDBInstanceInput) { in.EngineVersion = aws.String("9.6") }, "version", "InvalidParameterCombination"},
		{func(in *rds.CreateDBInstanceInput) { in.MasterUserPassword = aws.String("short") }, "password", "InvalidParameterValue"},
		{func(in *rds.CreateDBInstanceInput) { in.MasterUserPassword = aws.String("has/slash") }, "password slash", "InvalidParameterValue"},
		{func(in *rds.CreateDBInstanceInput) { in.MasterUsername = aws.String("_app") }, "user", "InvalidParameterValue"},
		{func(in *rds.CreateDBInstanceInput) { in.AllocatedStorage = aws.Int32(5) }, "storage", "InvalidParameterCombination"},
		{func(in *rds.CreateDBInstanceInput) { in.MultiAZ = aws.Bool(true) }, "multi-az", "InvalidParameterCombination"},
		{func(in *rds.CreateDBInstanceInput) { in.ManageMasterUserPassword = aws.Bool(true) }, "managed password", "InvalidParameterCombination"},
		{func(in *rds.CreateDBInstanceInput) { in.DBSubnetGroupName = aws.String("nope") }, "subnet group", "DBSubnetGroupNotFoundFault"},
		{func(in *rds.CreateDBInstanceInput) { in.DBParameterGroupName = aws.String("nope") }, "parameter group", "DBParameterGroupNotFound"},
		{func(in *rds.CreateDBInstanceInput) { in.DBParameterGroupName = aws.String("default.mysql8.0") }, "family", "InvalidParameterCombination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &rds.CreateDBInstanceInput{
				DBInstanceIdentifier: aws.String("db1"), DBInstanceClass: aws.String("db.t3.micro"),
				Engine: aws.String("postgres"), MasterUsername: aws.String("app"), MasterUserPassword: aws.String("password1"),
			}
			tc.mod(in)
			_, err := c.CreateDBInstance(ctx, in)
			wantCode(t, err, tc.code)
		})
	}
	if calls := fake.Calls(false); len(calls) != 0 {
		t.Fatalf("refused creates reached the engine: %+v", calls)
	}
	_, err := c.DescribeDBClusters(ctx, &rds.DescribeDBClustersInput{})
	wantCode(t, err, "InvalidAction")
}

func TestRDSGroups(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	c := rds.NewFromConfig(cfg)
	sg := must(c.CreateDBSubnetGroup(ctx, &rds.CreateDBSubnetGroupInput{
		DBSubnetGroupName: aws.String("App-Subnets"), DBSubnetGroupDescription: aws.String("app"),
		SubnetIds: []string{"subnet-1", "subnet-2"},
		Tags:      []rdstypes.Tag{{Key: aws.String("env"), Value: aws.String("dev")}},
	}))(t).DBSubnetGroup
	if aws.ToString(sg.DBSubnetGroupName) != "app-subnets" || len(sg.Subnets) != 2 ||
		aws.ToString(sg.Subnets[1].SubnetIdentifier) != "subnet-2" ||
		aws.ToString(sg.DBSubnetGroupArn) != "arn:aws:rds:us-east-1:000000000000:subgrp:app-subnets" {
		t.Fatalf("subnet group = %+v", sg)
	}
	_, err := c.CreateDBSubnetGroup(ctx, &rds.CreateDBSubnetGroupInput{
		DBSubnetGroupName: aws.String("app-subnets"), DBSubnetGroupDescription: aws.String("app"),
		SubnetIds: []string{"subnet-1"},
	})
	wantCode(t, err, "DBSubnetGroupAlreadyExists")
	must(c.ModifyDBSubnetGroup(ctx, &rds.ModifyDBSubnetGroupInput{
		DBSubnetGroupName: aws.String("app-subnets"), SubnetIds: []string{"subnet-3"},
	}))(t)
	groups := must(c.DescribeDBSubnetGroups(ctx, &rds.DescribeDBSubnetGroupsInput{}))(t)
	if len(groups.DBSubnetGroups) != 1 || len(groups.DBSubnetGroups[0].Subnets) != 1 {
		t.Fatalf("subnet groups = %+v", groups.DBSubnetGroups)
	}

	pg := must(c.CreateDBParameterGroup(ctx, &rds.CreateDBParameterGroupInput{
		DBParameterGroupName: aws.String("app-pg16"), DBParameterGroupFamily: aws.String("postgres16"),
		Description: aws.String("app"),
	}))(t).DBParameterGroup
	if aws.ToString(pg.DBParameterGroupArn) != "arn:aws:rds:us-east-1:000000000000:pg:app-pg16" {
		t.Fatalf("parameter group = %+v", pg)
	}
	_, err = c.CreateDBParameterGroup(ctx, &rds.CreateDBParameterGroupInput{
		DBParameterGroupName: aws.String("x"), DBParameterGroupFamily: aws.String("postgres9"), Description: aws.String("x"),
	})
	wantCode(t, err, "InvalidParameterValue")
	must(c.ModifyDBParameterGroup(ctx, &rds.ModifyDBParameterGroupInput{
		DBParameterGroupName: aws.String("app-pg16"),
		Parameters: []rdstypes.Parameter{{
			ParameterName: aws.String("log_min_duration_statement"), ParameterValue: aws.String("500"),
			ApplyMethod: rdstypes.ApplyMethodImmediate,
		}},
	}))(t)
	params := must(
		c.DescribeDBParameters(ctx, &rds.DescribeDBParametersInput{DBParameterGroupName: aws.String("app-pg16")}),
	)(
		t,
	)
	if len(params.Parameters) != 1 || aws.ToString(params.Parameters[0].ParameterValue) != "500" {
		t.Fatalf("parameters = %+v", params.Parameters)
	}
	def := must(c.DescribeDBParameterGroups(ctx, &rds.DescribeDBParameterGroupsInput{
		DBParameterGroupName: aws.String("default.postgres16"),
	}))(t)
	if len(def.DBParameterGroups) != 1 || aws.ToString(def.DBParameterGroups[0].DBParameterGroupFamily) != "postgres16" {
		t.Fatalf("default group = %+v", def.DBParameterGroups)
	}

	createPostgres(t, c, "db1", func(in *rds.CreateDBInstanceInput) {
		in.DBSubnetGroupName = aws.String("app-subnets")
		in.DBParameterGroupName = aws.String("app-pg16")
	})
	fake.Available()
	db := describeInstance(t, c, "db1")
	if db.DBSubnetGroup == nil || aws.ToString(db.DBSubnetGroup.DBSubnetGroupName) != "app-subnets" ||
		aws.ToString(db.DBParameterGroups[0].DBParameterGroupName) != "app-pg16" {
		t.Fatalf("instance groups = %+v %+v", db.DBSubnetGroup, db.DBParameterGroups)
	}
	_, err = c.DeleteDBSubnetGroup(ctx, &rds.DeleteDBSubnetGroupInput{DBSubnetGroupName: aws.String("app-subnets")})
	wantCode(t, err, "InvalidDBSubnetGroupStateFault")
	_, err = c.DeleteDBParameterGroup(ctx, &rds.DeleteDBParameterGroupInput{DBParameterGroupName: aws.String("app-pg16")})
	wantCode(t, err, "InvalidDBParameterGroupState")
	_, err = c.DeleteDBParameterGroup(
		ctx,
		&rds.DeleteDBParameterGroupInput{DBParameterGroupName: aws.String("default.postgres16")},
	)
	wantCode(t, err, "InvalidParameterValue")

	must(
		c.DeleteDBInstance(
			ctx,
			&rds.DeleteDBInstanceInput{DBInstanceIdentifier: aws.String("db1"), SkipFinalSnapshot: aws.Bool(true)},
		),
	)(
		t,
	)
	fake.Available()
	must(c.DeleteDBSubnetGroup(ctx, &rds.DeleteDBSubnetGroupInput{DBSubnetGroupName: aws.String("app-subnets")}))(t)
	must(c.DeleteDBParameterGroup(ctx, &rds.DeleteDBParameterGroupInput{DBParameterGroupName: aws.String("app-pg16")}))(t)
	_, err = c.DescribeDBSubnetGroups(ctx, &rds.DescribeDBSubnetGroupsInput{DBSubnetGroupName: aws.String("app-subnets")})
	wantCode(t, err, "DBSubnetGroupNotFoundFault")
}

// A driver that reaches engines at its own address (docker's 127.0.0.1)
// is what Describe reports.
func TestRDSHostAddress(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	fake.Host, fake.BasePort = "127.0.0.1", 49152
	c := rds.NewFromConfig(cfg)
	createPostgres(t, c, "db1", func(in *rds.CreateDBInstanceInput) {
		in.Engine = aws.String("mysql")
		in.EngineVersion = nil
		in.DBName = nil
	})
	fake.Available()
	db := describeInstance(t, c, "db1")
	if aws.ToString(db.Endpoint.Address) != "127.0.0.1" || aws.ToInt32(db.Endpoint.Port) != 49152 ||
		!strings.HasPrefix(aws.ToString(db.EngineVersion), "8.4.") {
		t.Fatalf("endpoint = %+v, version %s", db.Endpoint, aws.ToString(db.EngineVersion))
	}
}

// Disabling RDS, or resetting it, deletes its engines.
func TestRDSDisableDeletesEngines(t *testing.T) {
	cfg, fake, gw := setupEngines(t)
	c := rds.NewFromConfig(cfg)
	createPostgres(t, c, "db1")
	createPostgres(t, c, "db2")
	if n := len(fake.Running()); n != 2 {
		t.Fatalf("running = %d", n)
	}
	if err := gw.ResetServices("rds"); err != nil {
		t.Fatal(err)
	}
	if r := fake.Running(); len(r) != 0 {
		t.Fatalf("reset left %v running", r)
	}
	createPostgres(t, c, "db3")
	if err := gw.Disable("rds"); err != nil {
		t.Fatal(err)
	}
	if r := fake.Running(); len(r) != 0 {
		t.Fatalf("disable left %v running", r)
	}
}
