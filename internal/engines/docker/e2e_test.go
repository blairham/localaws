// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build enginese2e

// The Docker engine driver end to end, against a real gateway started with
// -engines docker on a real Docker daemon: CI's "Engines (docker)" job.
// LOCALAWS_E2E_ENDPOINT is the gateway's URL. go test never builds it
// without the enginese2e tag.

package docker_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/kafka"
	kafkatypes "github.com/aws/aws-sdk-go-v2/service/kafka/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/smithy-go"
	"github.com/twmb/franz-go/pkg/kgo"
)

func awsConfig(t *testing.T) aws.Config {
	t.Helper()
	endpoint := os.Getenv("LOCALAWS_E2E_ENDPOINT")
	if endpoint == "" {
		t.Fatal("LOCALAWS_E2E_ENDPOINT is not set: start the gateway with -engines docker")
	}
	cfg, err := config.LoadDefaultConfig(t.Context(),
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
		config.WithBaseEndpoint(endpoint),
	)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// eventually polls f every two seconds until it is done or the time is up.
func eventually(t *testing.T, within time.Duration, what string, f func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(within)
	var last error
	for time.Now().Before(deadline) {
		done, err := f()
		if done {
			return
		}
		last = err
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("%s: not within %s: %v", what, within, last)
}

func errorCode(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

func TestEngines(t *testing.T) {
	cfg := awsConfig(t)
	t.Run("rds-postgres", func(t *testing.T) {
		t.Parallel()
		testPostgres(t, rds.NewFromConfig(cfg))
	})
	t.Run("elasticache-valkey", func(t *testing.T) {
		t.Parallel()
		testValkey(t, elasticache.NewFromConfig(cfg))
	})
	t.Run("msk-kafka", func(t *testing.T) {
		t.Parallel()
		testKafka(t, kafka.NewFromConfig(cfg))
	})
}

// A Postgres instance is available at a host address that answers a
// startup message for its master user and database with an authentication
// request; deleted, it is gone.
func testPostgres(t *testing.T, c *rds.Client) {
	ctx := t.Context()
	_, err := c.CreateDBInstance(ctx, &rds.CreateDBInstanceInput{
		DBInstanceIdentifier: aws.String("e2e-pg"), DBInstanceClass: aws.String("db.t3.micro"),
		Engine: aws.String("postgres"), EngineVersion: aws.String("17"),
		MasterUsername: aws.String("app"), MasterUserPassword: aws.String("s3cret-pass"), DBName: aws.String("orders"),
		AllocatedStorage: aws.Int32(20),
	})
	if err != nil {
		t.Fatal(err)
	}
	var addr string
	eventually(t, 5*time.Minute, "the instance available", func() (bool, error) {
		out, err := c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String("e2e-pg")})
		if err != nil {
			return false, err
		}
		in := out.DBInstances[0]
		if aws.ToString(in.DBInstanceStatus) != "available" || in.Endpoint == nil {
			return false, fmt.Errorf("status %s", aws.ToString(in.DBInstanceStatus))
		}
		addr = net.JoinHostPort(aws.ToString(in.Endpoint.Address), strconv.Itoa(int(aws.ToInt32(in.Endpoint.Port))))
		return true, nil
	})
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Errorf("endpoint %s: want the host address", addr)
	}
	conn := dial(t, addr)
	var body []byte
	body = binary.BigEndian.AppendUint32(body, 196608)
	for _, s := range []string{"user", "app", "database", "orders", ""} {
		body = append(append(body, s...), 0)
	}
	msg := append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)), body...) //nolint:gosec // a few bytes
	if _, err := conn.Write(msg); err != nil {
		t.Fatal(err)
	}
	var head [9]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		t.Fatal(err)
	}
	// AuthenticationSASL (10, SCRAM) or MD5 (5): the server asks the master
	// user for a password.
	if head[0] != 'R' || (head[8] != 10 && head[8] != 5) {
		t.Fatalf("startup answered %q", head)
	}
	t.Logf("postgres at %s asks for authentication %d", addr, head[8])

	if _, err := c.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{
		DBInstanceIdentifier: aws.String("e2e-pg"), SkipFinalSnapshot: aws.Bool(true),
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Minute, "the instance deleted", func() (bool, error) {
		_, err := c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String("e2e-pg")})
		return errorCode(err) == "DBInstanceNotFound", err
	})
}

// A Valkey replication group of a primary and a replica: available at host
// addresses that answer PING, and what the primary is told the replica
// serves.
func testValkey(t *testing.T, c *elasticache.Client) {
	ctx := t.Context()
	_, err := c.CreateReplicationGroup(ctx, &elasticache.CreateReplicationGroupInput{
		ReplicationGroupId: aws.String("e2e-cache"), ReplicationGroupDescription: aws.String("e2e"),
		Engine: aws.String("valkey"), EngineVersion: aws.String("8.0"), NumCacheClusters: aws.Int32(2),
	})
	if err != nil {
		t.Fatal(err)
	}
	var primary, reader string
	eventually(t, 5*time.Minute, "the group available", func() (bool, error) {
		out, err := c.DescribeReplicationGroups(ctx, &elasticache.DescribeReplicationGroupsInput{
			ReplicationGroupId: aws.String("e2e-cache"),
		})
		if err != nil {
			return false, err
		}
		g := out.ReplicationGroups[0]
		if aws.ToString(g.Status) != "available" || len(g.NodeGroups) == 0 || g.NodeGroups[0].PrimaryEndpoint == nil {
			return false, fmt.Errorf("status %s", aws.ToString(g.Status))
		}
		p, r := g.NodeGroups[0].PrimaryEndpoint, g.NodeGroups[0].ReaderEndpoint
		primary = net.JoinHostPort(aws.ToString(p.Address), strconv.Itoa(int(aws.ToInt32(p.Port))))
		reader = net.JoinHostPort(aws.ToString(r.Address), strconv.Itoa(int(aws.ToInt32(r.Port))))
		return true, nil
	})
	if !strings.HasPrefix(primary, "127.0.0.1:") || primary == reader {
		t.Errorf("primary %s, reader %s: want two host addresses", primary, reader)
	}
	if got := redisCommand(t, primary, "PING"); got != "+PONG" {
		t.Fatalf("PING the primary: %q", got)
	}
	if got := redisCommand(t, primary, "SET", "e2e", "replicated"); got != "+OK" {
		t.Fatalf("SET: %q", got)
	}
	eventually(t, time.Minute, "the replica serving the primary's write", func() (bool, error) {
		got := redisCommand(t, reader, "GET", "e2e")
		return got == "replicated", fmt.Errorf("GET on the replica: %q", got)
	})
	t.Logf("valkey primary %s, replica %s", primary, reader)

	if _, err := c.DeleteReplicationGroup(ctx, &elasticache.DeleteReplicationGroupInput{
		ReplicationGroupId: aws.String("e2e-cache"),
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Minute, "the group deleted", func() (bool, error) {
		_, err := c.DescribeReplicationGroups(ctx, &elasticache.DescribeReplicationGroupsInput{
			ReplicationGroupId: aws.String("e2e-cache"),
		})
		return errorCode(err) == "ReplicationGroupNotFoundFault", err
	})
}

// An MSK cluster of three brokers is ACTIVE with three bootstrap brokers on
// host addresses, and a record produced through them is consumed back.
func testKafka(t *testing.T, c *kafka.Client) {
	ctx := t.Context()
	created, err := c.CreateCluster(ctx, &kafka.CreateClusterInput{
		ClusterName: aws.String("e2e-orders"), KafkaVersion: aws.String("3.9.x"), NumberOfBrokerNodes: aws.Int32(3),
		BrokerNodeGroupInfo: &kafkatypes.BrokerNodeGroupInfo{
			InstanceType: aws.String("kafka.m5.large"), ClientSubnets: []string{"subnet-a", "subnet-b", "subnet-c"},
		},
		EncryptionInfo: &kafkatypes.EncryptionInfo{EncryptionInTransit: &kafkatypes.EncryptionInTransit{
			ClientBroker: kafkatypes.ClientBrokerPlaintext,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	arn := created.ClusterArn
	eventually(t, 8*time.Minute, "the cluster ACTIVE", func() (bool, error) {
		out, err := c.DescribeCluster(ctx, &kafka.DescribeClusterInput{ClusterArn: arn})
		if err != nil {
			return false, err
		}
		return out.ClusterInfo.State == kafkatypes.ClusterStateActive, fmt.Errorf("state %s", out.ClusterInfo.State)
	})
	b, err := c.GetBootstrapBrokers(ctx, &kafka.GetBootstrapBrokersInput{ClusterArn: arn})
	if err != nil {
		t.Fatal(err)
	}
	brokers := strings.Split(aws.ToString(b.BootstrapBrokerString), ",")
	if len(brokers) != 3 || !strings.HasPrefix(brokers[0], "127.0.0.1:") {
		t.Fatalf("bootstrap brokers %q", brokers)
	}

	const topic = "e2e-orders"
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.AllowAutoTopicCreation(),
		kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := cl.ProduceSync(pctx, &kgo.Record{Topic: topic, Value: []byte("order-1")}).FirstErr(); err != nil {
		t.Fatalf("produce: %v", err)
	}
	for got := false; !got; {
		fetches := cl.PollFetches(pctx)
		if pctx.Err() != nil {
			t.Fatalf("consume: %v", pctx.Err())
		}
		fetches.EachRecord(func(r *kgo.Record) {
			if string(r.Value) == "order-1" {
				got = true
			}
		})
	}
	t.Logf("kafka brokers %v: produced and consumed one record", brokers)
	cl.Close()

	if _, err := c.DeleteCluster(ctx, &kafka.DeleteClusterInput{ClusterArn: arn}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Minute, "the cluster deleted", func() (bool, error) {
		_, err := c.DescribeCluster(ctx, &kafka.DescribeClusterInput{ClusterArn: arn})
		return errorCode(err) == "NotFoundException", err
	})
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })                 //nolint:errcheck // a test connection
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second)) //nolint:errcheck // reads fail on their own
	return conn
}

// redisCommand sends one command and returns the reply's first line, or a
// bulk string's value.
func redisCommand(t *testing.T, addr string, args ...string) string {
	t.Helper()
	conn := dial(t, addr)
	defer conn.Close() //nolint:errcheck // a test connection
	cmd := fmt.Sprintf("*%d\r\n", len(args))
	for _, a := range args {
		cmd += fmt.Sprintf("$%d\r\n%s\r\n", len(a), a)
	}
	if _, err := io.WriteString(conn, cmd); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "$") && line != "$-1" {
		v, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(v, "\r\n")
	}
	return line
}
