// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

// dollar is what a literal $ in a secret is written as in the file
// entryFile parses: config.ParseServices expands ${VAR} in passwords and
// tokens, and the gateway's are literal.
const (
	dollarVar = "LOCALCLOUD_DOLLAR"
	dollar    = "${" + dollarVar + "}"
)

func literal(s string) string { return strings.ReplaceAll(s, "$", dollar) }

func dollarEnv(k string) string {
	if k == dollarVar {
		return "$"
	}
	return ""
}

// entryFile is the services file with sp's engine as its one entry, read
// back with config.ParseServices so it has the stack's defaults and has
// passed its rules (AWS's).
func entryFile(sp Spec) (*config.File, error) {
	raw, err := rawEntry(sp)
	if err != nil {
		return nil, err
	}
	b, err := yaml.Marshal(raw)
	if err != nil {
		return nil, err
	}
	f, err := config.ParseServices(b, dollarEnv)
	if err != nil {
		return nil, fmt.Errorf("engine %s: %w", sp.Ref, err)
	}
	return f, nil
}

// rawEntry is sp as a services file entry, before ParseServices.
func rawEntry(sp Spec) (*config.File, error) {
	if len(sp.Hosts) == 0 {
		return nil, fmt.Errorf("engine %s: no host names", sp.Ref)
	}
	f := &config.File{Region: sp.Region}
	switch sp.Kind {
	case Postgres, MySQL:
		r := config.RDS{
			Endpoint: sp.Hosts[0], Engine: string(sp.Kind), Version: sp.Version, DBName: sp.Database,
			MasterUsername: sp.Username, MasterPassword: literal(sp.Password), Port: sp.Port,
			Parameters: maps.Clone(sp.Parameters),
		}
		if sp.StorageGiB > 0 {
			r.Storage = strconv.Itoa(sp.StorageGiB) + "Gi"
		}
		f.RDS = []config.RDS{r}
	case Redis, Valkey:
		e := config.ElastiCache{
			PrimaryEndpoint: sp.Hosts[0], Engine: string(sp.Kind), EngineVersion: sp.Version,
			AuthToken: literal(sp.AuthToken), NumCacheClusters: max(sp.Nodes, 1), Port: sp.Port,
			TransitEncryptionEnabled: sp.TLS, Parameters: maps.Clone(sp.Parameters),
		}
		if len(sp.Hosts) > 1 {
			e.ReaderEndpoint = sp.Hosts[1]
		}
		f.ElastiCache = []config.ElastiCache{e}
	case Kafka:
		if sp.Nodes != 0 && sp.Nodes != len(sp.Hosts) {
			return nil, fmt.Errorf("engine %s: %d brokers but %d broker names", sp.Ref, sp.Nodes, len(sp.Hosts))
		}
		m := config.MSK{
			ClusterName: mskClusterName(sp.Ref), KafkaVersion: sp.Version, Brokers: slices.Clone(sp.Hosts),
			NumberOfBrokerNodes: len(sp.Hosts),
		}
		m.EncryptionInfo.EncryptionInTransit.ClientBroker = clientBroker(sp)
		if len(sp.Parameters) > 0 {
			m.ConfigurationInfo = &config.MSKConfigurationInfo{ServerProperties: serverProperties(sp.Parameters)}
		}
		f.MSK = []config.MSK{m}
	default:
		return nil, fmt.Errorf("engine %s: kind %q is not postgres, mysql, redis, valkey or kafka", sp.Ref, sp.Kind)
	}
	return f, nil
}

// mskClusterName is the stand-in's cluster name: the engine's id (the
// cluster's name and its ARN's UUID, so clusters that reuse a name differ),
// shortened to MSK's 64 characters with a hash when longer.
func mskClusterName(r Ref) string {
	if len(r.ID) <= 64 {
		return r.ID
	}
	sum := sha256.Sum256([]byte(r.ID))
	return r.ID[:55] + "-" + hex.EncodeToString(sum[:4])
}

func clientBroker(sp Spec) string {
	switch {
	case sp.TLS && sp.Plaintext:
		return config.ClientBrokerTLSPlaintext
	case sp.TLS:
		return config.ClientBrokerTLS
	}
	return config.ClientBrokerPlaintext
}

// serverProperties is MSK's configuration as server.properties, by key.
func serverProperties(p map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(p)) {
		b.WriteString(k + "=" + p[k] + "\n")
	}
	return b.String()
}

// merge is the instance's whole services file: every entry, by engine, in
// a fixed order so the stack applies the same objects for the same state.
func merge(files map[string]*config.File) *config.File {
	out := &config.File{Region: config.DefaultRegion}
	for _, k := range slices.Sorted(maps.Keys(files)) {
		f := files[k]
		out.RDS = append(out.RDS, f.RDS...)
		out.ElastiCache = append(out.ElastiCache, f.ElastiCache...)
		out.MSK = append(out.MSK, f.MSK...)
	}
	return out
}

// names are the in-cluster names an entry takes: its workloads, its
// Services and the AWS names CoreDNS rewrites.
func names(f *config.File) []string {
	standIns, eps := stack.StandIns(f), stack.EndpointServices(f)
	out := make([]string, 0, len(standIns)+2*len(eps))
	for _, s := range standIns {
		out = append(out, s.Name)
	}
	for name, svc := range eps {
		out = append(out, name, svc)
	}
	return out
}

// errConflict is an engine whose names another engine of the instance
// already has: the same identifier in another region, say.
var errConflict = errors.New("names another engine already uses")

// conflict is an error when f takes a name one of others has.
func conflict(ref Ref, f *config.File, others map[string]*config.File) error {
	mine := names(f)
	for _, k := range slices.Sorted(maps.Keys(others)) {
		if k == ref.String() {
			continue
		}
		for _, n := range names(others[k]) {
			if slices.Contains(mine, n) {
				return fmt.Errorf("engine %s: %w (%s, engine %s): the driver runs every region's engines in one "+
					"namespace, so an identifier is used once", ref, errConflict, n, k)
			}
		}
	}
	return nil
}

func itoa(n int32) string { return strconv.Itoa(int(n)) }
