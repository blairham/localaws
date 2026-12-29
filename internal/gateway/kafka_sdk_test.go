// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kafka"
	kafkatypes "github.com/aws/aws-sdk-go-v2/service/kafka/types"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

func brokerGroup() *kafkatypes.BrokerNodeGroupInfo {
	return &kafkatypes.BrokerNodeGroupInfo{
		InstanceType:  aws.String("kafka.m5.large"),
		ClientSubnets: []string{"subnet-a", "subnet-b"},
	}
}

func TestKafkaWithoutEngines(t *testing.T) {
	cfg, _ := setup(t)
	c := kafka.NewFromConfig(cfg)
	v := must(c.ListKafkaVersions(ctx, &kafka.ListKafkaVersionsInput{}))(t)
	active := 0
	for _, k := range v.KafkaVersions {
		if k.Status == kafkatypes.KafkaVersionStatusActive {
			active++
		}
	}
	if active == 0 || len(v.KafkaVersions) == active {
		t.Fatalf("versions = %+v", v.KafkaVersions)
	}
	if l := must(c.ListClustersV2(ctx, &kafka.ListClustersV2Input{}))(t); len(l.ClusterInfoList) != 0 {
		t.Fatalf("clusters = %+v", l.ClusterInfoList)
	}
	_, err := c.CreateCluster(ctx, &kafka.CreateClusterInput{
		ClusterName: aws.String("orders"), KafkaVersion: aws.String("3.9.x"), NumberOfBrokerNodes: aws.Int32(2),
		BrokerNodeGroupInfo: brokerGroup(),
	})
	wantCode(t, err, "BadRequestException")
	if !strings.Contains(err.Error(), "Kubernetes") {
		t.Errorf("the error does not say how to get engines: %v", err)
	}
}

// A cluster is its engine: CREATING until the brokers serve, then ACTIVE
// with bootstrap brokers at AWS-shaped names and the listeners' ports.
func TestKafkaClusterLifecycle(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	c := kafka.NewFromConfig(cfg)
	conf := must(c.CreateConfiguration(ctx, &kafka.CreateConfigurationInput{
		Name: aws.String("orders-conf"), KafkaVersions: []string{"3.9.x"},
		ServerProperties: []byte("auto.create.topics.enable=true\n# a comment\nnum.partitions=3\n"),
	}))(t)
	if aws.ToInt64(conf.LatestRevision.Revision) != 1 || conf.State != kafkatypes.ConfigurationStateActive {
		t.Fatalf("configuration = %+v", conf)
	}
	_, err := c.CreateConfiguration(ctx, &kafka.CreateConfigurationInput{
		Name: aws.String("orders-conf"), ServerProperties: []byte("a=b"),
	})
	wantCode(t, err, "ConflictException")

	created := must(c.CreateCluster(ctx, &kafka.CreateClusterInput{
		ClusterName: aws.String("Orders"), KafkaVersion: aws.String("3.9.x"), NumberOfBrokerNodes: aws.Int32(2),
		BrokerNodeGroupInfo: brokerGroup(),
		EncryptionInfo: &kafkatypes.EncryptionInfo{EncryptionInTransit: &kafkatypes.EncryptionInTransit{
			ClientBroker: kafkatypes.ClientBrokerTlsPlaintext,
		}},
		ConfigurationInfo: &kafkatypes.ConfigurationInfo{Arn: conf.Arn, Revision: aws.Int64(1)},
		Tags:              map[string]string{"team": "orders"},
	}))(t)
	arn := created.ClusterArn
	if created.State != kafkatypes.ClusterStateCreating ||
		!strings.HasPrefix(aws.ToString(arn), "arn:aws:kafka:us-east-1:000000000000:cluster/Orders/") {
		t.Fatalf("created = %+v", created)
	}
	if len(fake.Running()) != 1 {
		t.Fatalf("engines = %v", fake.Running())
	}
	spec, _ := fake.Spec(fake.Running()[0])
	if spec.Kind != engines.Kafka || spec.Version != "3.9.x" || spec.Nodes != 2 || !spec.TLS || !spec.Plaintext ||
		spec.Port != 9092 || spec.TLSPort != 9094 || spec.Parameters["num.partitions"] != "3" || len(spec.Hosts) != 2 {
		t.Fatalf("engine spec = %+v", spec)
	}
	_, err = c.GetBootstrapBrokers(ctx, &kafka.GetBootstrapBrokersInput{ClusterArn: arn})
	wantCode(t, err, "BadRequestException")

	fake.Available()
	d := must(c.DescribeCluster(ctx, &kafka.DescribeClusterInput{ClusterArn: arn}))(t).ClusterInfo
	if d.State != kafkatypes.ClusterStateActive || aws.ToInt32(d.NumberOfBrokerNodes) != 2 ||
		aws.ToString(d.CurrentBrokerSoftwareInfo.ConfigurationArn) != aws.ToString(conf.Arn) ||
		d.EncryptionInfo.EncryptionInTransit.ClientBroker != kafkatypes.ClientBrokerTlsPlaintext ||
		d.Tags["team"] != "orders" || aws.ToString(d.CurrentVersion) == "" {
		t.Fatalf("described = %+v", d)
	}
	d2 := must(c.DescribeClusterV2(ctx, &kafka.DescribeClusterV2Input{ClusterArn: arn}))(t).ClusterInfo
	if d2.ClusterType != kafkatypes.ClusterTypeProvisioned || d2.Provisioned == nil ||
		aws.ToString(d2.Provisioned.BrokerNodeGroupInfo.InstanceType) != "kafka.m5.large" {
		t.Fatalf("described v2 = %+v", d2)
	}

	b := must(c.GetBootstrapBrokers(ctx, &kafka.GetBootstrapBrokersInput{ClusterArn: arn}))(t)
	name := regexp.MustCompile(`^b-1\.orders\.[a-z][a-z0-9]{5}\.c2\.kafka\.us-east-1\.amazonaws\.com:9092,b-2\.`)
	if !name.MatchString(aws.ToString(b.BootstrapBrokerString)) ||
		!strings.Contains(aws.ToString(b.BootstrapBrokerStringTls), ":9094,b-2.") || b.BootstrapBrokerStringSaslIam != nil {
		t.Fatalf("brokers = %s / %s", aws.ToString(b.BootstrapBrokerString), aws.ToString(b.BootstrapBrokerStringTls))
	}
	nodes := must(c.ListNodes(ctx, &kafka.ListNodesInput{ClusterArn: arn}))(t)
	if len(nodes.NodeInfoList) != 2 || aws.ToFloat64(nodes.NodeInfoList[1].BrokerNodeInfo.BrokerId) != 2 ||
		!strings.HasPrefix(nodes.NodeInfoList[1].BrokerNodeInfo.Endpoints[0], "b-2.orders.") {
		t.Fatalf("nodes = %+v", nodes.NodeInfoList)
	}

	l1 := must(c.ListClusters(ctx, &kafka.ListClustersInput{ClusterNameFilter: aws.String("Ord")}))(t)
	l2 := must(c.ListClustersV2(ctx, &kafka.ListClustersV2Input{ClusterTypeFilter: aws.String("SERVERLESS")}))(t)
	if len(l1.ClusterInfoList) != 1 || len(l2.ClusterInfoList) != 0 {
		t.Fatalf("lists = %d %d", len(l1.ClusterInfoList), len(l2.ClusterInfoList))
	}
	_, err = c.CreateClusterV2(ctx, &kafka.CreateClusterV2Input{
		ClusterName: aws.String("Orders"),
		Provisioned: &kafkatypes.ProvisionedRequest{
			KafkaVersion: aws.String("3.9.x"), NumberOfBrokerNodes: aws.Int32(2), BrokerNodeGroupInfo: brokerGroup(),
		},
	})
	wantCode(t, err, "ConflictException")

	must(c.TagResource(ctx, &kafka.TagResourceInput{ResourceArn: arn, Tags: map[string]string{"env": "dev"}}))(t)
	must(c.UntagResource(ctx, &kafka.UntagResourceInput{ResourceArn: arn, TagKeys: []string{"team"}}))(t)
	tags := must(c.ListTagsForResource(ctx, &kafka.ListTagsForResourceInput{ResourceArn: arn}))(t)
	if len(tags.Tags) != 1 || tags.Tags["env"] != "dev" {
		t.Fatalf("tags = %v", tags.Tags)
	}
	confs := must(c.ListConfigurations(ctx, &kafka.ListConfigurationsInput{}))(t)
	if len(confs.Configurations) != 1 {
		t.Fatalf("configurations = %+v", confs.Configurations)
	}
	rev := must(c.DescribeConfigurationRevision(ctx, &kafka.DescribeConfigurationRevisionInput{
		Arn: conf.Arn, Revision: aws.Int64(1),
	}))(t)
	if !strings.Contains(string(rev.ServerProperties), "num.partitions=3") {
		t.Fatalf("revision = %s", rev.ServerProperties)
	}
	if dc := must(
		c.DescribeConfiguration(ctx, &kafka.DescribeConfigurationInput{Arn: conf.Arn}),
	)(
		t,
	); aws.ToString(
		dc.Name,
	) != "orders-conf" {
		t.Fatalf("configuration = %+v", dc)
	}

	_, err = c.DeleteCluster(ctx, &kafka.DeleteClusterInput{ClusterArn: arn, CurrentVersion: aws.String("K0")})
	wantCode(t, err, "BadRequestException")
	del := must(c.DeleteCluster(ctx, &kafka.DeleteClusterInput{ClusterArn: arn, CurrentVersion: d.CurrentVersion}))(t)
	if del.State != kafkatypes.ClusterStateDeleting {
		t.Fatalf("deleting = %s", del.State)
	}
	fake.Available()
	_, err = c.DescribeCluster(ctx, &kafka.DescribeClusterInput{ClusterArn: arn})
	wantCode(t, err, "NotFoundException")
}

func TestKafkaHostAddresses(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	fake.Host, fake.BasePort = "127.0.0.1", 19092
	c := kafka.NewFromConfig(cfg)
	created := must(c.CreateClusterV2(ctx, &kafka.CreateClusterV2Input{
		ClusterName: aws.String("events"),
		Provisioned: &kafkatypes.ProvisionedRequest{
			KafkaVersion: aws.String("4.1.x.kraft"), NumberOfBrokerNodes: aws.Int32(2), BrokerNodeGroupInfo: brokerGroup(),
		},
	}))(t)
	fake.Available()
	b := must(c.GetBootstrapBrokers(ctx, &kafka.GetBootstrapBrokersInput{ClusterArn: created.ClusterArn}))(t)
	if aws.ToString(b.BootstrapBrokerStringTls) != "127.0.0.1:19092,127.0.0.1:19093" || b.BootstrapBrokerString != nil {
		t.Fatalf("brokers = %+v %+v", aws.ToString(b.BootstrapBrokerStringTls), b.BootstrapBrokerString)
	}
}

func TestKafkaValidation(t *testing.T) {
	cfg, fake, _ := setupEngines(t)
	c := kafka.NewFromConfig(cfg)
	for _, tc := range []struct {
		mod  func(*kafka.CreateClusterInput)
		name string
	}{
		{func(in *kafka.CreateClusterInput) { in.ClusterName = aws.String("-bad") }, "name"},
		{func(in *kafka.CreateClusterInput) { in.KafkaVersion = aws.String("2.8.1") }, "version"},
		{func(in *kafka.CreateClusterInput) { in.KafkaVersion = aws.String("3.6.0") }, "deprecated version"},
		{func(in *kafka.CreateClusterInput) { in.NumberOfBrokerNodes = aws.Int32(3) }, "brokers per subnet"},
		{func(in *kafka.CreateClusterInput) { in.BrokerNodeGroupInfo.ClientSubnets = []string{"subnet-a"} }, "one subnet"},
		{func(in *kafka.CreateClusterInput) {
			in.BrokerNodeGroupInfo.InstanceType = aws.String("express.m7g.large")
		}, "express"},
		{func(in *kafka.CreateClusterInput) {
			in.ClientAuthentication = &kafkatypes.ClientAuthentication{Sasl: &kafkatypes.Sasl{Iam: &kafkatypes.Iam{Enabled: aws.Bool(true)}}}
		}, "iam"},
		{func(in *kafka.CreateClusterInput) {
			in.ConfigurationInfo = &kafkatypes.ConfigurationInfo{Arn: aws.String("arn:aws:kafka:us-east-1:000000000000:configuration/x/y"), Revision: aws.Int64(1)}
		}, "configuration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &kafka.CreateClusterInput{
				ClusterName: aws.String("c1"), KafkaVersion: aws.String("3.9.x"), NumberOfBrokerNodes: aws.Int32(2),
				BrokerNodeGroupInfo: brokerGroup(),
			}
			tc.mod(in)
			_, err := c.CreateCluster(ctx, in)
			wantCode(t, err, "BadRequestException")
		})
	}
	_, err := c.CreateClusterV2(ctx, &kafka.CreateClusterV2Input{
		ClusterName: aws.String("sl"), Serverless: &kafkatypes.ServerlessRequest{
			VpcConfigs: []kafkatypes.VpcConfig{{SubnetIds: []string{"subnet-a"}}},
		},
	})
	wantCode(t, err, "BadRequestException")
	if calls := fake.Calls(false); len(calls) != 0 {
		t.Fatalf("refused creates reached the engine: %+v", calls)
	}
	_, err = c.DescribeCluster(
		ctx,
		&kafka.DescribeClusterInput{ClusterArn: aws.String("arn:aws:kafka:us-east-1:000000000000:cluster/nope/x-1")},
	)
	wantCode(t, err, "NotFoundException")
	_, err = c.ListReplicators(ctx, &kafka.ListReplicatorsInput{})
	wantCode(t, err, "UnknownOperationException")
}

func TestKafkaDisableDeletesEngines(t *testing.T) {
	cfg, fake, gw := setupEngines(t)
	c := kafka.NewFromConfig(cfg)
	must(c.CreateCluster(ctx, &kafka.CreateClusterInput{
		ClusterName: aws.String("c1"), KafkaVersion: aws.String("3.9.x"), NumberOfBrokerNodes: aws.Int32(2),
		BrokerNodeGroupInfo: brokerGroup(),
	}))(t)
	if err := gw.Disable("kafka"); err != nil {
		t.Fatal(err)
	}
	if r := fake.Running(); len(r) != 0 {
		t.Fatalf("disable left %v running", r)
	}
}
