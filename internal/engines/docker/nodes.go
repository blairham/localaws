// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// The labels on everything the driver makes: containers and volumes.
const (
	labelManaged = "io.localcloud.managed-by"
	managedBy    = "localcloud"
	// labelOwner is the gateway that made it (Config.Owner): Delete,
	// disable, reset and the sweeps at start and Close remove only what
	// carries their own.
	labelOwner = "io.localcloud.aws.engine.owner"
	labelRef   = "io.localcloud.aws.engine.ref"
	labelNode  = "io.localcloud.aws.engine.node"
	labelKind  = "io.localcloud.aws.engine.kind"
)

// The ports a Kafka broker listens on in its container: clients (published
// on the host), the brokers among themselves, and the KRaft controllers.
const (
	kafkaInternalPort   = 19092
	kafkaControllerPort = 9093
	kafkaDataDir        = "/var/lib/kafka/data"
)

// nodeCount is how many containers spec runs: one for a database, a
// primary and its replicas for a cache, the brokers for Kafka.
func nodeCount(spec engines.Spec) int {
	if spec.Kind == engines.Postgres || spec.Kind == engines.MySQL {
		return 1
	}
	return max(spec.Nodes, 1)
}

func shortHash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:4])
}

// nodeName is the i'th node's container (and volume, and network alias)
// name: readable, and unique per gateway and engine.
func (d *Driver) nodeName(ref engines.Ref, i int) string {
	id := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, ref.ID)
	if len(id) > 30 {
		id = id[:30]
	}
	return fmt.Sprintf("localaws-%s-%s-%s-%d", ref.Service, id, shortHash(d.owner, ref.String()), i)
}

func (d *Driver) labels(spec engines.Spec, i int) map[string]string {
	return map[string]string{
		labelManaged: managedBy,
		labelOwner:   d.owner,
		labelRef:     spec.String(),
		labelNode:    strconv.Itoa(i),
		labelKind:    string(spec.Kind),
	}
}

// configHash is what decides that a running engine must be made again: a
// database's master password is not in it (a new one is set in place).
func configHash(spec engines.Spec, image string) string {
	// A cache's AUTH token is on its servers' command line, so a new one
	// makes them again; it goes in hashed.
	access := sha256.Sum256([]byte(spec.AuthToken))
	in := struct {
		Params   map[string]string
		Kind     engines.Kind
		Image    string
		Access   string
		Username string
		Database string
		Nodes    int
	}{spec.Parameters, spec.Kind, image, hex.EncodeToString(access[:]), spec.Username, spec.Database, nodeCount(spec)}
	b, _ := json.Marshal(in) //nolint:errcheck // plain values always marshal
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// node is one container to create.
type node struct {
	files    map[string][]byte // put into initDir before the container starts
	initDir  string
	name     string
	image    string
	mount    string
	env      []string
	cmd      []string
	port     int // the engine's port in the container
	hostPort int // the published port; zero lets the daemon pick
}

// nodeFor is the i'th node of spec. hostPort is Kafka's, which brokers
// advertise and so must be chosen before they start.
func (d *Driver) nodeFor(spec engines.Spec, image string, i, hostPort int) node {
	n := node{name: d.nodeName(spec.Ref, i), image: image, port: enginePort(spec.Kind), hostPort: hostPort}
	switch spec.Kind {
	case engines.Postgres:
		n.mount = "/var/lib/postgresql/data"
		if postgresMajor(image) >= 18 {
			// The postgres 18 images keep data under a versioned directory.
			n.mount = "/var/lib/postgresql"
		}
		n.env = []string{"POSTGRES_USER=" + spec.Username, "POSTGRES_PASSWORD=" + spec.Password}
		if spec.Database != "" {
			n.env = append(n.env, "POSTGRES_DB="+spec.Database)
		}
		if args := settings(spec.Parameters, "-c", "%s=%s"); len(args) > 0 {
			n.cmd = append([]string{postgres}, args...)
		}
	case engines.MySQL:
		n.mount = "/var/lib/mysql"
		n.env = []string{"MYSQL_ROOT_PASSWORD=" + spec.Password}
		if spec.Database != "" {
			n.env = append(n.env, "MYSQL_DATABASE="+spec.Database)
		}
		if spec.Username != "root" {
			// The image's MYSQL_USER is granted only its own database; RDS's
			// master user has every privilege.
			n.initDir = "/docker-entrypoint-initdb.d"
			n.files = map[string][]byte{"00-master-user.sql": []byte(fmt.Sprintf(
				"CREATE USER %s@'%%' IDENTIFIED BY %s;\nGRANT ALL PRIVILEGES ON *.* TO %s@'%%' WITH GRANT OPTION;\n",
				sqlString(spec.Username), sqlString(spec.Password), sqlString(spec.Username),
			))}
		}
		n.cmd = settings(spec.Parameters, "", "--%s=%s")
	case engines.Valkey, engines.Redis:
		n.mount = "/data"
		n.cmd = d.cacheCmd(spec, image, i, n.port)
	case engines.Kafka:
		n.mount = kafkaDataDir
		n.env = d.kafkaEnv(spec, i, hostPort)
	}
	return n
}

// postgres is the Postgres server's command and its maintenance database.
const postgres = "postgres"

// cacheCmd is the i'th cache node's server command: replicas follow the
// primary by its name on the network.
func (d *Driver) cacheCmd(spec engines.Spec, image string, i, port int) []string {
	server := "redis-server"
	if spec.Kind == engines.Valkey {
		server = "valkey-server"
	}
	cmd := []string{server}
	if spec.AuthToken != "" {
		cmd = append(cmd, "--requirepass", spec.AuthToken, "--masterauth", spec.AuthToken)
	}
	if i > 0 {
		replicaOf := "--replicaof"
		if strings.HasPrefix(image, "redis:4.") {
			replicaOf = "--slaveof"
		}
		cmd = append(cmd, replicaOf, d.nodeName(spec.Ref, 0), strconv.Itoa(port))
	}
	for _, k := range slices.Sorted(maps.Keys(spec.Parameters)) {
		cmd = append(cmd, "--"+k, spec.Parameters[k])
	}
	return cmd
}

// settings are the parameters as command-line flags, RDS's own (rds.*)
// left out.
func settings(params map[string]string, flag, format string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(params)) {
		if strings.HasPrefix(k, "rds.") {
			continue
		}
		if flag != "" {
			out = append(out, flag)
		}
		out = append(out, fmt.Sprintf(format, k, params[k]))
	}
	return out
}

func sqlString(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", "''") + "'"
}

func sqlIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// kafkaReserved are the settings the driver makes itself: a configuration
// cannot move a broker's listeners, roles or storage.
var kafkaReserved = []string{
	"node.id", "process.roles", "listeners", "advertised.listeners", "listener.security.protocol.map",
	"controller.listener.names", "inter.broker.listener.name", "controller.quorum.voters",
	"controller.quorum.bootstrap.servers", "log.dirs", "log.dir",
}

// kafkaEnv configures the i'th broker of a KRaft quorum of every node,
// each a broker and a controller, through the apache/kafka image's
// KAFKA_* variables.
func (d *Driver) kafkaEnv(spec engines.Spec, i, hostPort int) []string {
	n := nodeCount(spec)
	voters := make([]string, n)
	for j := range n {
		voters[j] = fmt.Sprintf("%d@%s:%d", j+1, d.nodeName(spec.Ref, j), kafkaControllerPort)
	}
	props := map[string]string{
		"node.id":       strconv.Itoa(i + 1),
		"process.roles": "broker,controller",
		"listeners": fmt.Sprintf(
			"CLIENT://:9092,INTERNAL://:%d,CONTROLLER://:%d",
			kafkaInternalPort,
			kafkaControllerPort,
		),
		"advertised.listeners": fmt.Sprintf(
			"CLIENT://127.0.0.1:%d,INTERNAL://%s:%d",
			hostPort,
			d.nodeName(spec.Ref, i),
			kafkaInternalPort,
		),
		"listener.security.protocol.map":           "CLIENT:PLAINTEXT,INTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT",
		"controller.listener.names":                "CONTROLLER",
		"inter.broker.listener.name":               "INTERNAL",
		"controller.quorum.voters":                 strings.Join(voters, ","),
		"log.dirs":                                 kafkaDataDir,
		"offsets.topic.replication.factor":         strconv.Itoa(min(n, 3)),
		"transaction.state.log.replication.factor": strconv.Itoa(min(n, 3)),
		"transaction.state.log.min.isr":            strconv.Itoa(min(n, 2)),
		"group.initial.rebalance.delay.ms":         "0",
	}
	for k, v := range spec.Parameters {
		if !slices.Contains(kafkaReserved, k) {
			props[k] = v
		}
	}
	env := make([]string, 0, len(props)+2)
	env = append(env, "CLUSTER_ID="+kafkaClusterID(d.owner, spec.Ref), "KAFKA_HEAP_OPTS=-Xmx512M -Xms256M")
	for _, k := range slices.Sorted(maps.Keys(props)) {
		env = append(env, kafkaVar(k)+"="+props[k])
	}
	return env
}

// kafkaVar is the apache/kafka image's variable for a property: dots are
// underscores, underscores doubled, dashes tripled.
func kafkaVar(prop string) string {
	r := strings.NewReplacer("_", "__", "-", "___", ".", "_")
	return "KAFKA_" + strings.ToUpper(r.Replace(prop))
}

// kafkaClusterID is the engine's KRaft cluster ID, the same for every
// broker and every time the engine is made.
func kafkaClusterID(owner string, ref engines.Ref) string {
	h := sha256.Sum256([]byte(owner + "\x00" + ref.String()))
	return base64.RawURLEncoding.EncodeToString(h[:16])
}

// createBody is the Docker API's container create request for n.
func (d *Driver) createBody(spec engines.Spec, n node, i int, network string) map[string]any {
	port := strconv.Itoa(n.port) + "/tcp"
	hostPort := ""
	if n.hostPort != 0 {
		hostPort = strconv.Itoa(n.hostPort)
	}
	body := map[string]any{
		"Image":        n.image,
		"Hostname":     n.name,
		keyLabels:      d.labels(spec, i),
		"Env":          n.env,
		"ExposedPorts": map[string]any{port: map[string]any{}},
		"HostConfig": map[string]any{
			"PortBindings": map[string]any{port: []map[string]string{{"HostIp": "127.0.0.1", "HostPort": hostPort}}},
			"Mounts":       []map[string]any{{"Type": "volume", "Source": n.name, "Target": n.mount}},
			"NetworkMode":  network,
		},
		"NetworkingConfig": map[string]any{
			"EndpointsConfig": map[string]any{network: map[string]any{"Aliases": []string{n.name}}},
		},
	}
	if len(n.cmd) > 0 {
		body["Cmd"] = n.cmd
	}
	return body
}
