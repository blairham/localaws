// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/kafka"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/localcloud-io/localcloud/pack"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// probes are control-plane calls, one per service that has one here, made
// with the real SDK against the installed image: each needs nothing but the
// service running (no engine), so a service the image does not route, or
// answers in the wrong shape, fails the run.
var probes = map[string]func(ctx context.Context, cfg aws.Config) error{
	"kafka": func(ctx context.Context, cfg aws.Config) error {
		c := kafka.NewFromConfig(cfg)
		v, err := c.ListKafkaVersions(ctx, &kafka.ListKafkaVersionsInput{})
		if err != nil {
			return err
		}
		if len(v.KafkaVersions) == 0 {
			return errors.New("no Kafka versions")
		}
		l, err := c.ListClustersV2(ctx, &kafka.ListClustersV2Input{})
		if err != nil {
			return err
		}
		if len(l.ClusterInfoList) != 0 {
			return fmt.Errorf("a fresh install has %d clusters", len(l.ClusterInfoList))
		}
		return nil
	},
	"elasticache": func(ctx context.Context, cfg aws.Config) error {
		c := elasticache.NewFromConfig(cfg)
		v, err := c.DescribeCacheEngineVersions(ctx, &elasticache.DescribeCacheEngineVersionsInput{
			Engine: aws.String("valkey"),
		})
		if err != nil {
			return err
		}
		if len(v.CacheEngineVersions) == 0 {
			return errors.New("no valkey engine versions")
		}
		g, err := c.DescribeReplicationGroups(ctx, &elasticache.DescribeReplicationGroupsInput{})
		if err != nil {
			return err
		}
		if len(g.ReplicationGroups) != 0 {
			return fmt.Errorf("a fresh install has %d replication groups", len(g.ReplicationGroups))
		}
		return nil
	},
	"rds": func(ctx context.Context, cfg aws.Config) error {
		c := rds.NewFromConfig(cfg)
		v, err := c.DescribeDBEngineVersions(ctx, &rds.DescribeDBEngineVersionsInput{Engine: aws.String("postgres")})
		if err != nil {
			return err
		}
		if len(v.DBEngineVersions) == 0 {
			return errors.New("no postgres engine versions")
		}
		in, err := c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{})
		if err != nil {
			return err
		}
		if len(in.DBInstances) != 0 {
			return fmt.Errorf("a fresh install has %d DB instances", len(in.DBInstances))
		}
		return nil
	},
}

// runProbes installs every service and runs each probe against it.
func runProbes(t *testing.T, s cluster.Session, opts map[string]string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	p := New("test")
	if _, err := p.Install(ctx, s, pack.Request{Services: gateway.Services, Options: opts}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := p.Uninstall(cleanup, s); err != nil {
			t.Errorf("uninstall: %v", err)
		}
	})
	access, err := p.Access(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	cfg := aws.Config{
		Region:       access.Env["AWS_REGION"],
		Credentials:  credentials.NewStaticCredentialsProvider("test", "test", ""),
		BaseEndpoint: aws.String(access.Env["AWS_ENDPOINT_URL"]),
	}
	for name, probe := range probes {
		t.Run(name, func(t *testing.T) {
			if err := probe(ctx, cfg); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
}

// Every probe is for a service the gateway has.
func TestProbesNameServices(t *testing.T) {
	for name := range probes {
		if !slices.Contains(gateway.Services, name) {
			t.Errorf("probe for %s, which the gateway does not serve", name)
		}
	}
}
