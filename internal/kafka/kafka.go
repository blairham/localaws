// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kafka emulates Amazon MSK's control plane (REST-JSON, signing
// name kafka) for provisioned clusters: CreateCluster and CreateClusterV2,
// describe, list, delete, bootstrap brokers and nodes; configurations
// (stored, and passed to the engine as its server.properties); Kafka
// versions; tags. Each cluster is a real Kafka engine, which an engines
// driver runs; its state is the engine's.
//
// Not here: serverless clusters, IAM, SCRAM and mutual TLS client
// authentication, changes to a cluster's brokers, storage or version, MSK
// Connect and replicators. Their routes are UnknownOperationException, and
// the options that ask for them are BadRequestException.
package kafka

import (
	"context"
	"encoding/json"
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

// Name is MSK's signing name, which names its engines.
const Name = "kafka"

const (
	portPlaintext    = 9092
	portTLS          = 9094
	maxBrokers       = 30
	closeEngineGrace = 30 * time.Second
	stateActive      = "ACTIVE"
	typeProvisioned  = "PROVISIONED"
	clientBrokerTLS  = "TLS"
	clientBrokerBoth = "TLS_PLAINTEXT"
	clientBrokerNone = "PLAINTEXT"
)

// Service is the MSK emulator.
type Service struct {
	engines engines.Engines
	regions map[string]*region
	mux     *http.ServeMux
	mu      sync.Mutex
}

type region struct {
	clusters       map[string]*cluster // by ARN
	configurations map[string]*configuration
}

// New returns an MSK emulator whose clusters run on drv.
func New(drv engines.Engines) *Service {
	s := &Service{engines: drv, regions: map[string]*region{}, mux: http.NewServeMux()}
	for _, rt := range []struct {
		h       handler
		pattern string
		op      string
		status  int
	}{
		{s.createCluster, "POST /v1/clusters", "CreateCluster", http.StatusOK},
		{s.createClusterV2, "POST /api/v2/clusters", "CreateClusterV2", http.StatusOK},
		{s.listClusters, "GET /v1/clusters", "ListClusters", http.StatusOK},
		{s.listClustersV2, "GET /api/v2/clusters", "ListClustersV2", http.StatusOK},
		{s.describeCluster, "GET /v1/clusters/{arn}", "DescribeCluster", http.StatusOK},
		{s.describeClusterV2, "GET /api/v2/clusters/{arn}", "DescribeClusterV2", http.StatusOK},
		{s.deleteCluster, "DELETE /v1/clusters/{arn}", "DeleteCluster", http.StatusOK},
		{s.bootstrapBrokers, "GET /v1/clusters/{arn}/bootstrap-brokers", "GetBootstrapBrokers", http.StatusOK},
		{s.listNodes, "GET /v1/clusters/{arn}/nodes", "ListNodes", http.StatusOK},
		{s.createConfiguration, "POST /v1/configurations", "CreateConfiguration", http.StatusOK},
		{s.listConfigurations, "GET /v1/configurations", "ListConfigurations", http.StatusOK},
		{s.describeConfiguration, "GET /v1/configurations/{arn}", "DescribeConfiguration", http.StatusOK},
		{
			s.describeRevision, "GET /v1/configurations/{arn}/revisions/{revision}",
			"DescribeConfigurationRevision", http.StatusOK,
		},
		{s.listKafkaVersions, "GET /v1/kafka-versions", "ListKafkaVersions", http.StatusOK},
		{s.tagResource, "POST /v1/tags/{arn}", "TagResource", http.StatusNoContent},
		{s.untagResource, "DELETE /v1/tags/{arn}", "UntagResource", http.StatusNoContent},
		{s.listTags, "GET /v1/tags/{arn}", "ListTagsForResource", http.StatusOK},
	} {
		s.mux.HandleFunc(rt.pattern, s.serve(rt.op, rt.status, rt.h))
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, awsproto.Errorf(http.StatusNotFound, "UnknownOperationException",
			"localaws's MSK does not serve %s %s", r.Method, r.URL.Path))
	})
	return s
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// handler is one operation: the request and its body, to the response's
// value.
type handler func(r *http.Request, body []byte) (any, error)

func (s *Service) serve(op string, status int, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		awsproto.SetOperation(r, op)
		body, err := awsproto.ReadBody(r)
		if err != nil {
			writeError(w, badRequest("%v", err))
			return
		}
		s.mu.Lock()
		out, err := h(r, body)
		s.mu.Unlock()
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("X-Amzn-Requestid", awsproto.NewID())
		if status == http.StatusNoContent {
			w.WriteHeader(status)
			return
		}
		buf, err := json.Marshal(out)
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(buf) //nolint:errcheck // the client went away; nothing to do
	}
}

// writeError writes an MSK error: its code in X-Amzn-ErrorType, which the
// SDKs read, and a {"message"} body.
func writeError(w http.ResponseWriter, err error) {
	var e *awsproto.Error
	if !errors.As(err, &e) {
		e = &awsproto.Error{
			Status:  http.StatusInternalServerError,
			Code:    "InternalServerErrorException",
			Message: err.Error(),
		}
	}
	w.Header().Set("X-Amzn-Errortype", e.Code)
	w.Header().Set("X-Amzn-Requestid", awsproto.NewID())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": e.Message}) //nolint:errcheck // best effort
}

func badRequest(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "BadRequestException", format, args...)
}

func notFound(format string, args ...any) error {
	return awsproto.Errorf(http.StatusNotFound, "NotFoundException", format, args...)
}

func conflict(format string, args ...any) error {
	return awsproto.Errorf(http.StatusConflict, "ConflictException", format, args...)
}

func engineError(err error) error {
	if errors.Is(err, engines.ErrNoDriver) || errors.Is(err, engines.ErrUnsupported) {
		return badRequest("%v", err)
	}
	return awsproto.Errorf(http.StatusInternalServerError, "InternalServerErrorException", "the engine: %v", err)
}

func decode(body []byte, v any) error {
	if strings.TrimSpace(string(body)) == "" {
		return nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return badRequest("The request body is not valid JSON: %v", err)
	}
	return nil
}

func (s *Service) region(r *http.Request) *region {
	name := awsproto.Region(r)
	reg, ok := s.regions[name]
	if !ok {
		reg = &region{clusters: map[string]*cluster{}, configurations: map[string]*configuration{}}
		s.regions[name] = reg
	}
	return reg
}

// Close deletes every cluster's engine: the service is disabled or reset.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), closeEngineGrace)
	defer cancel()
	var errs []error
	for _, reg := range s.regions {
		for _, c := range reg.clusters {
			errs = append(errs, s.engines.Delete(ctx, c.ref()))
		}
	}
	s.regions = map[string]*region{}
	return errors.Join(errs...)
}

// resourceARN is an ARN for a named MSK resource: AWS ends it with a UUID
// and a revision of the name's use.
func resourceARN(r *http.Request, kind, name string) string {
	return awsproto.ARN(Name, awsproto.Region(r), kind+"/"+name+"/"+awsproto.NewID()+"-2")
}

// namePattern is MSK's rule for cluster and configuration names.
var namePattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z-]{0,63}$`)

// ---- Kafka versions ----

type kafkaVersion struct {
	version string
	active  bool
}

// kafkaVersions are the versions MSK lists, in order, and whether it still
// creates clusters with each:
// https://docs.aws.amazon.com/msk/latest/developerguide/supported-kafka-versions.html
var kafkaVersions = []kafkaVersion{
	{"3.6.0", false},
	{"3.7.x", false},
	{"3.7.x.kraft", false},
	{"3.8.x", true},
	{"3.8.x.kraft", true},
	{"3.9.x", true},
	{"3.9.x.kraft", true},
	{"4.0.x.kraft", true},
	{"4.1.x.kraft", true},
}

func checkVersion(v string) error {
	i := slices.IndexFunc(kafkaVersions, func(k kafkaVersion) bool { return k.version == v })
	switch {
	case v == "":
		return badRequest("kafkaVersion is required.")
	case i < 0:
		return badRequest("Unsupported KafkaVersion [%s].", v)
	case !kafkaVersions[i].active:
		return badRequest("Kafka version %s is no longer supported for new clusters.", v)
	}
	return nil
}

func (s *Service) listKafkaVersions(*http.Request, []byte) (any, error) {
	type version struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	out := make([]version, 0, len(kafkaVersions))
	for _, k := range kafkaVersions {
		st := stateActive
		if !k.active {
			st = "DEPRECATED"
		}
		out = append(out, version{Status: st, Version: k.version})
	}
	return map[string]any{"kafkaVersions": out}, nil
}

// ---- configurations ----

type configuration struct {
	created     time.Time
	tags        map[string]string
	name        string
	arn         string
	description string
	versions    []string
	revisions   []revision
}

type revision struct {
	created          time.Time
	description      string
	serverProperties []byte
}

type wireRevision struct {
	CreationTime time.Time `json:"creationTime"`
	Description  string    `json:"description,omitempty"`
	Revision     int       `json:"revision"`
}

type wireConfiguration struct {
	CreationTime   time.Time    `json:"creationTime"`
	Arn            string       `json:"arn"`
	Name           string       `json:"name"`
	Description    string       `json:"description"`
	State          string       `json:"state"`
	KafkaVersions  []string     `json:"kafkaVersions"`
	LatestRevision wireRevision `json:"latestRevision"`
}

func (c *configuration) wire() wireConfiguration {
	last := len(c.revisions)
	return wireConfiguration{
		CreationTime: c.created, Arn: c.arn, Name: c.name, Description: c.description, State: stateActive,
		KafkaVersions: c.versions,
		LatestRevision: wireRevision{
			CreationTime: c.revisions[last-1].created, Description: c.revisions[last-1].description, Revision: last,
		},
	}
}

func (s *Service) createConfiguration(r *http.Request, body []byte) (any, error) {
	var in struct {
		Name             string   `json:"name"`
		Description      string   `json:"description"`
		KafkaVersions    []string `json:"kafkaVersions"`
		ServerProperties []byte   `json:"serverProperties"`
	}
	if err := decode(body, &in); err != nil {
		return nil, err
	}
	if !namePattern.MatchString(in.Name) {
		return nil, badRequest("Invalid configuration name %q.", in.Name)
	}
	if len(in.ServerProperties) == 0 {
		return nil, badRequest("serverProperties is required.")
	}
	if _, err := parseProperties(in.ServerProperties); err != nil {
		return nil, err
	}
	for _, v := range in.KafkaVersions {
		if err := checkVersion(v); err != nil {
			return nil, err
		}
	}
	reg := s.region(r)
	for _, c := range reg.configurations {
		if c.name == in.Name {
			return nil, conflict("A configuration with the name %s already exists.", in.Name)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	c := &configuration{
		created: now, name: in.Name, arn: resourceARN(r, "configuration", in.Name),
		description: in.Description, versions: in.KafkaVersions, tags: map[string]string{},
		revisions: []revision{{created: now, description: in.Description, serverProperties: in.ServerProperties}},
	}
	if c.versions == nil {
		c.versions = []string{}
	}
	reg.configurations[c.arn] = c
	w := c.wire()
	w.Description, w.KafkaVersions = "", nil
	return w, nil
}

// parseProperties parses server.properties: key=value lines, # comments.
func parseProperties(b []byte) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, badRequest("serverProperties line %q is not key=value.", line)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

func (s *Service) findConfiguration(r *http.Request) (*configuration, error) {
	arn := r.PathValue("arn")
	c, ok := s.region(r).configurations[arn]
	if !ok {
		return nil, notFound("The configuration %s does not exist.", arn)
	}
	return c, nil
}

func (s *Service) describeConfiguration(r *http.Request, _ []byte) (any, error) {
	c, err := s.findConfiguration(r)
	if err != nil {
		return nil, err
	}
	return c.wire(), nil
}

func (s *Service) describeRevision(r *http.Request, _ []byte) (any, error) {
	c, err := s.findConfiguration(r)
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(r.PathValue("revision"))
	if err != nil || n < 1 || n > len(c.revisions) {
		return nil, notFound("Revision %s of configuration %s does not exist.", r.PathValue("revision"), c.arn)
	}
	rev := c.revisions[n-1]
	return map[string]any{
		"arn": c.arn, "creationTime": rev.created, "description": rev.description, "revision": n,
		"serverProperties": rev.serverProperties,
	}, nil
}

func (s *Service) listConfigurations(r *http.Request, _ []byte) (any, error) {
	reg := s.region(r)
	out := make([]wireConfiguration, 0, len(reg.configurations))
	for _, arn := range sortedKeys(reg.configurations) {
		out = append(out, reg.configurations[arn].wire())
	}
	return map[string]any{"configurations": out}, nil
}

// ---- tags ----

func (s *Service) tagsOf(r *http.Request) (map[string]string, error) {
	arn := r.PathValue("arn")
	reg := s.region(r)
	if c, ok := reg.clusters[arn]; ok {
		return c.tags, nil
	}
	if c, ok := reg.configurations[arn]; ok {
		return c.tags, nil
	}
	return nil, notFound("The resource %s does not exist.", arn)
}

func (s *Service) tagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		Tags map[string]string `json:"tags"`
	}
	if err := decode(body, &in); err != nil {
		return nil, err
	}
	tags, err := s.tagsOf(r)
	if err != nil {
		return nil, err
	}
	for k, v := range in.Tags {
		tags[k] = v
	}
	return struct{}{}, nil
}

func (s *Service) untagResource(r *http.Request, _ []byte) (any, error) {
	tags, err := s.tagsOf(r)
	if err != nil {
		return nil, err
	}
	for _, k := range r.URL.Query()["tagKeys"] {
		delete(tags, k)
	}
	return struct{}{}, nil
}

func (s *Service) listTags(r *http.Request, _ []byte) (any, error) {
	tags, err := s.tagsOf(r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tags": tags}, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
