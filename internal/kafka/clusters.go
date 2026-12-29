// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// cluster is a provisioned MSK cluster.
type cluster struct {
	created        time.Time
	endpoint       engines.Endpoint
	engineStatus   engines.Status
	tags           map[string]string
	parameters     map[string]string
	name           string
	arn            string
	region         string
	version        string
	instanceType   string
	clientBroker   string
	currentVersion string
	configARN      string
	subnets        []string
	securityGroups []string
	hosts          []string
	brokers        int
	volumeSize     int
	configRevision int
	inCluster      bool
	deleting       bool
}

func (c *cluster) ref() engines.Ref {
	// The ARN's last part (a UUID) tells apart clusters that reuse a name.
	return engines.Ref{Service: Name, Region: c.region, ID: c.name + "-" + c.arn[strings.LastIndexByte(c.arn, '/')+1:]}
}

func (c *cluster) plaintext() bool { return c.clientBroker != clientBrokerTLS }
func (c *cluster) tls() bool       { return c.clientBroker != clientBrokerNone }

func (c *cluster) spec() engines.Spec {
	sp := engines.Spec{
		Ref: c.ref(), Kind: engines.Kafka, Version: c.version, Hosts: c.hosts, Nodes: c.brokers,
		StorageGiB: c.volumeSize, Parameters: c.parameters, TLS: c.tls(), Plaintext: c.plaintext(),
	}
	switch {
	case c.plaintext() && c.tls():
		sp.Port, sp.TLSPort = portPlaintext, portTLS
	case c.plaintext():
		sp.Port = portPlaintext
	default:
		sp.Port = portTLS
	}
	return sp
}

// state is the cluster's state in MSK's words.
func (c *cluster) state() string {
	if c.deleting {
		return "DELETING"
	}
	switch c.engineStatus.State {
	case engines.Available:
		return stateActive
	case engines.Restarting:
		return "REBOOTING_BROKER"
	case engines.Modifying:
		return "UPDATING"
	case engines.Deleting:
		return "DELETING"
	case engines.Failed, engines.Gone:
		return "FAILED"
	}
	return "CREATING"
}

func (s *Service) refresh(r *http.Request, c *cluster) bool {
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

// live are the region's clusters, refreshed, those whose deletion
// finished dropped.
func (s *Service) live(r *http.Request, reg *region) map[string]*cluster {
	for arn, c := range reg.clusters {
		if !s.refresh(r, c) {
			delete(reg.clusters, arn)
		}
	}
	return reg.clusters
}

// ---- the wire's shapes ----

type enabled struct {
	Enabled bool `json:"enabled"`
}

type brokerNodeGroupInfo struct {
	StorageInfo *struct {
		EbsStorageInfo *struct {
			VolumeSize int `json:"volumeSize"`
		} `json:"ebsStorageInfo,omitempty"`
	} `json:"storageInfo,omitempty"`
	InstanceType         string   `json:"instanceType"`
	BrokerAZDistribution string   `json:"brokerAZDistribution,omitempty"`
	ClientSubnets        []string `json:"clientSubnets"`
	SecurityGroups       []string `json:"securityGroups,omitempty"`
}

type clientAuthentication struct {
	Sasl *struct {
		Iam   *enabled `json:"iam,omitempty"`
		Scram *enabled `json:"scram,omitempty"`
	} `json:"sasl,omitempty"`
	TLS *struct {
		CertificateAuthorityArnList []string `json:"certificateAuthorityArnList,omitempty"`
		Enabled                     bool     `json:"enabled"`
	} `json:"tls,omitempty"`
	Unauthenticated *enabled `json:"unauthenticated,omitempty"`
}

type encryptionInTransit struct {
	InCluster    *bool  `json:"inCluster,omitempty"`
	ClientBroker string `json:"clientBroker,omitempty"`
}

type encryptionInfo struct {
	EncryptionAtRest *struct {
		DataVolumeKMSKeyID string `json:"dataVolumeKMSKeyId"`
	} `json:"encryptionAtRest,omitempty"`
	EncryptionInTransit *encryptionInTransit `json:"encryptionInTransit,omitempty"`
}

type configurationInfo struct {
	Arn      string `json:"arn"`
	Revision int    `json:"revision"`
}

// provisionedRequest is what CreateCluster takes, and CreateClusterV2's
// provisioned.
type provisionedRequest struct {
	BrokerNodeGroupInfo  *brokerNodeGroupInfo  `json:"brokerNodeGroupInfo"`
	ClientAuthentication *clientAuthentication `json:"clientAuthentication"`
	ConfigurationInfo    *configurationInfo    `json:"configurationInfo"`
	EncryptionInfo       *encryptionInfo       `json:"encryptionInfo"`
	KafkaVersion         string                `json:"kafkaVersion"`
	NumberOfBrokerNodes  int                   `json:"numberOfBrokerNodes"`
}

type softwareInfo struct {
	ConfigurationArn      string `json:"configurationArn,omitempty"`
	KafkaVersion          string `json:"kafkaVersion"`
	ConfigurationRevision int    `json:"configurationRevision,omitempty"`
}

type wireAuth struct {
	Sasl struct {
		Iam   enabled `json:"iam"`
		Scram enabled `json:"scram"`
	} `json:"sasl"`
	TLS             enabled `json:"tls"`
	Unauthenticated enabled `json:"unauthenticated"`
}

type wireEncryption struct {
	EncryptionInTransit struct {
		ClientBroker string `json:"clientBroker"`
		InCluster    bool   `json:"inCluster"`
	} `json:"encryptionInTransit"`
}

type wireProvisioned struct {
	EnhancedMonitoring        string              `json:"enhancedMonitoring"`
	BrokerNodeGroupInfo       brokerNodeGroupInfo `json:"brokerNodeGroupInfo"`
	CurrentBrokerSoftwareInfo softwareInfo        `json:"currentBrokerSoftwareInfo"`
	EncryptionInfo            wireEncryption      `json:"encryptionInfo"`
	NumberOfBrokerNodes       int                 `json:"numberOfBrokerNodes"`
	ClientAuthentication      wireAuth            `json:"clientAuthentication"`
}

type clusterInfo struct {
	CreationTime   time.Time         `json:"creationTime"`
	Tags           map[string]string `json:"tags"`
	ClusterArn     string            `json:"clusterArn"`
	ClusterName    string            `json:"clusterName"`
	State          string            `json:"state"`
	CurrentVersion string            `json:"currentVersion"`
	wireProvisioned
}

type clusterV2 struct {
	CreationTime   time.Time         `json:"creationTime"`
	Provisioned    *wireProvisioned  `json:"provisioned"`
	Tags           map[string]string `json:"tags"`
	ClusterArn     string            `json:"clusterArn"`
	ClusterName    string            `json:"clusterName"`
	ClusterType    string            `json:"clusterType"`
	State          string            `json:"state"`
	CurrentVersion string            `json:"currentVersion"`
}

func (c *cluster) provisioned() wireProvisioned {
	p := wireProvisioned{
		BrokerNodeGroupInfo: brokerNodeGroupInfo{
			InstanceType: c.instanceType, BrokerAZDistribution: "DEFAULT",
			ClientSubnets: c.subnets, SecurityGroups: c.securityGroups,
		},
		CurrentBrokerSoftwareInfo: softwareInfo{
			KafkaVersion: c.version, ConfigurationArn: c.configARN, ConfigurationRevision: c.configRevision,
		},
		EnhancedMonitoring:  "DEFAULT",
		NumberOfBrokerNodes: c.brokers,
	}
	p.ClientAuthentication.Unauthenticated.Enabled = true
	p.EncryptionInfo.EncryptionInTransit.ClientBroker = c.clientBroker
	p.EncryptionInfo.EncryptionInTransit.InCluster = c.inCluster
	return p
}

func (c *cluster) v1() clusterInfo {
	return clusterInfo{
		CreationTime: c.created, Tags: c.tags, ClusterArn: c.arn, ClusterName: c.name, State: c.state(),
		CurrentVersion: c.currentVersion, wireProvisioned: c.provisioned(),
	}
}

func (c *cluster) v2() clusterV2 {
	p := c.provisioned()
	return clusterV2{
		CreationTime: c.created, Provisioned: &p, Tags: c.tags, ClusterArn: c.arn, ClusterName: c.name,
		ClusterType: typeProvisioned, State: c.state(), CurrentVersion: c.currentVersion,
	}
}

// ---- create ----

func (s *Service) createCluster(r *http.Request, body []byte) (any, error) {
	var in struct {
		Tags        map[string]string `json:"tags"`
		ClusterName string            `json:"clusterName"`
		provisionedRequest
	}
	if err := decode(body, &in); err != nil {
		return nil, err
	}
	c, err := s.create(r, in.ClusterName, in.Tags, &in.provisionedRequest)
	if err != nil {
		return nil, err
	}
	return clusterRef{ClusterArn: c.arn, ClusterName: c.name, State: c.state()}, nil
}

// clusterRef is what CreateCluster(V2) and DeleteCluster answer.
type clusterRef struct {
	ClusterArn  string `json:"clusterArn"`
	ClusterName string `json:"clusterName,omitempty"`
	ClusterType string `json:"clusterType,omitempty"`
	State       string `json:"state"`
}

// clusterList is what ListClusters and ListClustersV2 answer.
type clusterList[T any] struct {
	ClusterInfoList []T `json:"clusterInfoList"`
}

func (s *Service) createClusterV2(r *http.Request, body []byte) (any, error) {
	var in struct {
		Tags        map[string]string   `json:"tags"`
		Provisioned *provisionedRequest `json:"provisioned"`
		ClusterName string              `json:"clusterName"`
		Serverless  json.RawMessage     `json:"serverless"`
	}
	if err := decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.Serverless) > 0 && string(in.Serverless) != "null" {
		return nil, badRequest("localaws's MSK does not create serverless clusters.")
	}
	if in.Provisioned == nil {
		return nil, badRequest("provisioned is required.")
	}
	c, err := s.create(r, in.ClusterName, in.Tags, in.Provisioned)
	if err != nil {
		return nil, err
	}
	return clusterRef{ClusterArn: c.arn, ClusterName: c.name, ClusterType: typeProvisioned, State: c.state()}, nil
}

func (s *Service) create(
	r *http.Request,
	name string,
	tags map[string]string,
	in *provisionedRequest,
) (*cluster, error) {
	if !namePattern.MatchString(name) {
		return nil, badRequest("Invalid cluster name %q: letters, digits and hyphens, at most 64.", name)
	}
	reg := s.region(r)
	for _, c := range s.live(r, reg) {
		if c.name == name {
			return nil, conflict("A cluster with the name %s already exists.", name)
		}
	}
	c := &cluster{
		name: name, region: awsproto.Region(r), created: time.Now().UTC().Truncate(time.Second),
		arn: resourceARN(r, "cluster", name), tags: tags, inCluster: true, clientBroker: clientBrokerTLS,
		currentVersion: "K" + awsproto.RandomString(13, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"),
		volumeSize:     1000,
	}
	if c.tags == nil {
		c.tags = map[string]string{}
	}
	if err := s.configure(reg, c, in); err != nil {
		return nil, err
	}
	hash := awsproto.DNSHash(c.arn, 6)
	for i := 1; i <= c.brokers; i++ {
		c.hosts = append(c.hosts, fmt.Sprintf("b-%d.%s.%s.c2.kafka.%s.amazonaws.com",
			i, strings.ToLower(name), hash, c.region))
	}
	ep, st, err := s.engines.Ensure(r.Context(), c.spec())
	if err != nil {
		return nil, engineError(err)
	}
	c.endpoint, c.engineStatus = ep, st
	reg.clusters[c.arn] = c
	return c, nil
}

// configure validates a provisioned cluster's settings into c.
func (s *Service) configure(reg *region, c *cluster, in *provisionedRequest) error {
	if err := checkVersion(in.KafkaVersion); err != nil {
		return err
	}
	c.version = in.KafkaVersion
	if err := configureBrokers(c, in); err != nil {
		return err
	}
	if err := configureSecurity(c, in); err != nil {
		return err
	}
	if ci := in.ConfigurationInfo; ci != nil {
		cfg, ok := reg.configurations[ci.Arn]
		if !ok {
			return badRequest("The configuration %s does not exist.", ci.Arn)
		}
		if ci.Revision < 1 || ci.Revision > len(cfg.revisions) {
			return badRequest("Revision %d of configuration %s does not exist.", ci.Revision, ci.Arn)
		}
		if len(cfg.versions) > 0 && !contains(cfg.versions, c.version) {
			return badRequest("The configuration %s does not support Kafka version %s.", ci.Arn, c.version)
		}
		props, err := parseProperties(cfg.revisions[ci.Revision-1].serverProperties)
		if err != nil {
			return err
		}
		c.configARN, c.configRevision, c.parameters = ci.Arn, ci.Revision, props
	}
	return nil
}

func configureBrokers(c *cluster, in *provisionedRequest) error {
	b := in.BrokerNodeGroupInfo
	if b == nil {
		return badRequest("brokerNodeGroupInfo is required.")
	}
	if !strings.HasPrefix(b.InstanceType, "kafka.") {
		return badRequest("Unsupported instanceType %q: localaws's MSK runs standard brokers (kafka.*).", b.InstanceType)
	}
	c.instanceType = b.InstanceType
	if n := len(b.ClientSubnets); n < 2 || n > 3 {
		return badRequest("Specify two or three clientSubnets, in different Availability Zones.")
	}
	c.subnets, c.securityGroups = b.ClientSubnets, b.SecurityGroups
	if b.StorageInfo != nil && b.StorageInfo.EbsStorageInfo != nil && b.StorageInfo.EbsStorageInfo.VolumeSize != 0 {
		c.volumeSize = b.StorageInfo.EbsStorageInfo.VolumeSize
		if c.volumeSize < 1 || c.volumeSize > 16384 {
			return badRequest("volumeSize must be from 1 to 16384 GiB.")
		}
	}
	c.brokers = in.NumberOfBrokerNodes
	if c.brokers < 1 || c.brokers > maxBrokers {
		return badRequest("numberOfBrokerNodes must be from 1 to %d.", maxBrokers)
	}
	if c.brokers%len(c.subnets) != 0 {
		return badRequest("The number of broker nodes must be a multiple of the number of clientSubnets (%d).",
			len(c.subnets))
	}
	return nil
}

func configureSecurity(c *cluster, in *provisionedRequest) error {
	if a := in.ClientAuthentication; a != nil {
		if a.Sasl != nil && (a.Sasl.Iam != nil && a.Sasl.Iam.Enabled || a.Sasl.Scram != nil && a.Sasl.Scram.Enabled) {
			return badRequest("localaws's MSK does not support SASL (IAM or SCRAM) client authentication.")
		}
		if a.TLS != nil && (a.TLS.Enabled || len(a.TLS.CertificateAuthorityArnList) > 0) {
			return badRequest("localaws's MSK does not support mutual TLS client authentication.")
		}
		if a.Unauthenticated != nil && !a.Unauthenticated.Enabled {
			return badRequest("Clients must be allowed to connect unauthenticated: localaws's MSK has no other " +
				"client authentication.")
		}
	}
	if e := in.EncryptionInfo; e != nil && e.EncryptionInTransit != nil {
		t := e.EncryptionInTransit
		switch t.ClientBroker {
		case "":
		case clientBrokerTLS, clientBrokerBoth, clientBrokerNone:
			c.clientBroker = t.ClientBroker
		default:
			return badRequest("Invalid clientBroker %q: TLS, TLS_PLAINTEXT or PLAINTEXT.", t.ClientBroker)
		}
		if t.InCluster != nil {
			c.inCluster = *t.InCluster
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ---- describe, list, delete ----

func (s *Service) find(r *http.Request) (*cluster, error) {
	arn := r.PathValue("arn")
	reg := s.region(r)
	c, ok := reg.clusters[arn]
	if !ok || !s.refresh(r, c) {
		delete(reg.clusters, arn)
		return nil, notFound("Cluster %s does not exist.", arn)
	}
	return c, nil
}

func (s *Service) describeCluster(r *http.Request, _ []byte) (any, error) {
	c, err := s.find(r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"clusterInfo": c.v1()}, nil
}

func (s *Service) describeClusterV2(r *http.Request, _ []byte) (any, error) {
	c, err := s.find(r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"clusterInfo": c.v2()}, nil
}

// listed are the clusters a list call names, by name prefix, in name order.
func (s *Service) listed(r *http.Request) []*cluster {
	reg := s.region(r)
	prefix := r.URL.Query().Get("clusterNameFilter")
	live := s.live(r, reg)
	var out []*cluster
	for _, arn := range sortedKeys(live) {
		if c := live[arn]; strings.HasPrefix(c.name, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (s *Service) listClusters(r *http.Request, _ []byte) (any, error) {
	listed := s.listed(r)
	out := make([]clusterInfo, 0, len(listed))
	for _, c := range listed {
		out = append(out, c.v1())
	}
	return clusterList[clusterInfo]{out}, nil
}

func (s *Service) listClustersV2(r *http.Request, _ []byte) (any, error) {
	if t := r.URL.Query().Get("clusterTypeFilter"); t != "" && t != typeProvisioned {
		return clusterList[clusterV2]{[]clusterV2{}}, nil
	}
	listed := s.listed(r)
	out := make([]clusterV2, 0, len(listed))
	for _, c := range listed {
		out = append(out, c.v2())
	}
	return clusterList[clusterV2]{out}, nil
}

func (s *Service) deleteCluster(r *http.Request, _ []byte) (any, error) {
	c, err := s.find(r)
	if err != nil {
		return nil, err
	}
	if v := r.URL.Query().Get("currentVersion"); v != "" && v != c.currentVersion {
		return nil, badRequest("The cluster's current version is %s, not %s.", c.currentVersion, v)
	}
	if c.deleting {
		return nil, badRequest("Cluster %s is already being deleted.", c.arn)
	}
	if err := s.engines.Delete(r.Context(), c.ref()); err != nil {
		return nil, engineError(err)
	}
	c.deleting = true
	return clusterRef{ClusterArn: c.arn, State: c.state()}, nil
}

// ---- brokers ----

// broker is the i'th broker's address: the driver's, or the name given it
// with the listener's port.
func (c *cluster) broker(i int, tlsListener bool) string {
	a := c.endpoint.At(i)
	host := a.Host
	if host == "" {
		host = c.hosts[i]
	}
	sp := c.spec()
	port := a.Port
	if port == 0 {
		port = sp.Port
	}
	if tlsListener && sp.TLSPort != 0 {
		port = a.TLSPort
		if port == 0 {
			port = sp.TLSPort
		}
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func (c *cluster) brokerString(tlsListener bool) string {
	out := make([]string, c.brokers)
	for i := range out {
		out[i] = c.broker(i, tlsListener)
	}
	return strings.Join(out, ",")
}

func (s *Service) bootstrapBrokers(r *http.Request, _ []byte) (any, error) {
	c, err := s.find(r)
	if err != nil {
		return nil, err
	}
	if c.state() != stateActive {
		return nil, badRequest("Cluster %s is in state %s; its brokers are listed once it is ACTIVE.", c.arn, c.state())
	}
	out := map[string]string{}
	if c.plaintext() {
		out["bootstrapBrokerString"] = c.brokerString(false)
	}
	if c.tls() {
		out["bootstrapBrokerStringTls"] = c.brokerString(true)
	}
	return out, nil
}

func (s *Service) listNodes(r *http.Request, _ []byte) (any, error) {
	c, err := s.find(r)
	if err != nil {
		return nil, err
	}
	type brokerNodeInfo struct {
		CurrentBrokerSoftwareInfo softwareInfo `json:"currentBrokerSoftwareInfo"`
		ClientSubnet              string       `json:"clientSubnet"`
		ClientVpcIPAddress        string       `json:"clientVpcIpAddress"`
		Endpoints                 []string     `json:"endpoints"`
		BrokerID                  float64      `json:"brokerId"`
	}
	type nodeInfo struct {
		AddedToClusterTime string         `json:"addedToClusterTime"`
		InstanceType       string         `json:"instanceType"`
		NodeARN            string         `json:"nodeARN"`
		NodeType           string         `json:"nodeType"`
		BrokerNodeInfo     brokerNodeInfo `json:"brokerNodeInfo"`
	}
	uuid := c.arn[strings.LastIndexByte(c.arn, '/')+1:]
	out := make([]nodeInfo, 0, c.brokers)
	for i := range c.brokers {
		host, _, _ := strings.Cut(c.broker(i, false), ":")
		out = append(out, nodeInfo{
			AddedToClusterTime: c.created.Format(time.RFC3339),
			InstanceType:       c.instanceType,
			NodeARN:            awsproto.ARN(Name, c.region, fmt.Sprintf("broker/%s/%s/%d", c.name, uuid, i+1)),
			NodeType:           "BROKER",
			BrokerNodeInfo: brokerNodeInfo{
				CurrentBrokerSoftwareInfo: softwareInfo{KafkaVersion: c.version},
				ClientSubnet:              c.subnets[i%len(c.subnets)],
				ClientVpcIPAddress:        fmt.Sprintf("10.0.%d.%d", i%len(c.subnets), 10+i),
				Endpoints:                 []string{host},
				BrokerID:                  float64(i + 1),
			},
		})
	}
	return map[string]any{"nodeInfoList": out}, nil
}
