// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/kafka"
	kafkatypes "github.com/aws/aws-sdk-go-v2/service/kafka/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/smithy-go"
	"github.com/blairham/cluster-providers/addon"
	kpcluster "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/runtime"
	"github.com/blairham/stack-spec/backends"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// The plugins this repository publishes, end to end: built binaries in the
// directory LOCALCLOUD_PLUGINS_E2E_DIR names (localaws, eks, kind-aws),
// found and dialed over the plugin protocol by cluster-providers' runtime,
// exactly as kind-compose's host does once it has verified and fetched
// them, on scratch kind clusters the runtime makes and deletes. CI's
// "E2E (kind)" job; it also needs LOCALCLOUD_EKS_E2E=1, docker, and the
// images make image and make image-eks build.
const (
	pluginsDirEnv  = "LOCALCLOUD_PLUGINS_E2E_DIR"
	e2eOwner       = "lca-e2e"
	scratchCluster = "scratch-lca-e2e"
	scratchKindAWS = "scratch-lca-e2e-kind-aws"
	// projectB is the namespace of a second project on the cluster, whose
	// eks add-on has servicesOnly (backend shared).
	projectB = "shop-b"
	// providerProject is the namespace of a project on the kind-aws
	// provider's cluster, whose eks add-on has servicesOnly (backend
	// kind-aws).
	providerProject = "shop-p"
	region          = "us-east-1"
	// The engines' host port pool and the NodePorts it maps to, one for
	// one (eks/engines' defaults), and the gateway's 4566.
	poolSize, firstHostPort, firstNodePort = 50, 4510, 30510
)

// dirSource finds a plugin's binary by the last segment of its address.
type dirSource struct{ dir string }

func (s dirSource) Plugin(_ context.Context, address string) (string, error) {
	p := filepath.Join(s.dir, path.Base(address))
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("plugin %s: %w", address, err)
	}
	return p, nil
}

// backendsFile is what a kind-compose project would write: the plugins by
// their published addresses, a kind cluster with the gateway's port and the
// engines' pool published, and both add-ons.
func backendsFile() string {
	var ports strings.Builder
	ports.WriteString("          - {hostPort: 4566, containerPort: 30566}\n")
	for i := range poolSize {
		fmt.Fprintf(&ports, "          - {hostPort: %d, containerPort: %d}\n", firstHostPort+i, firstNodePort+i)
	}
	return `plugins:
  localcloud-io/cluster/addon/localaws: ">= 0.0.0"
  localcloud-io/cluster/addon/eks: ">= 0.0.0"
  localcloud-io/cluster/provider/kind-aws: ">= 0.0.0"
default: plain
defaults:
  engine: web
backends:
  plain:
    cluster:
      provider: kind
      options:
        ports:
` + ports.String() + `    addons:
      - name: localaws
        options:
          image: ` + gatewayImage + `
          engines: true
          services: [s3, sqs, rds, elasticache, kafka]
      - name: eks
        options:
          image: ` + image + `
          namespace: shop
          config: |
            name: ` + scratchCluster + `
            rds:
              - endpoint: orders-db.abc123.us-east-1.rds.amazonaws.com
                engine: postgres
                version: "17"
                dbName: orders
                masterUsername: app
                masterPassword: e2e-orders-pass
            s3:
              buckets: [e2e-bucket]
            podIdentity:
              - namespace: shop
                serviceAccount: app
                roleArn: arn:aws:iam::000000000000:role/app
                s3: {read: [e2e-bucket], write: [e2e-bucket]}
  shared:
    cluster:
      provider: kind
      options:
        ports:
` + ports.String() + `    addons:
      - name: eks
        options:
          image: ` + image + `
          namespace: ` + projectB + `
          servicesOnly: true
          config: |
            name: ` + scratchCluster + `
            rds:
              - endpoint: orders-db.b2c3d4.us-east-1.rds.amazonaws.com
                engine: postgres
                version: "17"
                dbName: orders
                masterUsername: app
                masterPassword: e2e-orders-b-pass
            s3:
              buckets: [e2e-bucket-b]
            podIdentity:
              - namespace: ` + projectB + `
                serviceAccount: app
                roleArn: arn:aws:iam::000000000000:role/app-b
                s3: {read: [e2e-bucket-b], write: [e2e-bucket-b]}
  kind-aws:
    cluster:
      provider: kind-aws
      options:
        image: ` + image + `
        clusterOnly: true
    addons:
      - name: eks
        options:
          image: ` + image + `
          namespace: ` + providerProject + `
          servicesOnly: true
          config: |
            name: ` + scratchKindAWS + `
            rds:
              - endpoint: orders-db.c3d4e5.us-east-1.rds.amazonaws.com
                engine: postgres
                version: "17"
                dbName: orders
                masterUsername: app
                masterPassword: e2e-orders-p-pass
`
}

func resolve(t *testing.T, reg *backends.Registry, backend string) *backends.Resolved {
	t.Helper()
	src := strings.Replace(backendsFile(), "default: plain", "default: "+backend, 1)
	f, err := backends.Decode("backends.yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	r, err := backends.Resolve(backends.Input{Project: f}, reg)
	if err != nil {
		t.Fatalf("resolving backend %s: %v", backend, err)
	}
	return r
}

func choice(t *testing.T, r *backends.Resolved, name string) runtime.AddonChoice {
	t.Helper()
	for _, c := range runtime.AddonChoices(r) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("the backend has no add-on %s", name)
	return runtime.AddonChoice{}
}

// TestPluginsOnKind brings a scratch kind cluster up through the runtime,
// installs the localaws add-on from its plugin and drives the gateway (S3,
// SQS, and RDS, ElastiCache and MSK over engines in the cluster), installs
// the eks add-on beside it (Pod Identity, STS, an RDS instance and an S3
// bucket a pod reaches), gives a second project the eks add-on with
// servicesOnly (testServicesOnly), uninstalls both to nothing of theirs and deletes
// the cluster; then makes a second scratch cluster with provider: kind-aws
// through its plugin, with clusterOnly as kind-compose passes it, finds
// kind-aws's cert-manager ready on it, installs the eks add-on with
// servicesOnly and an RDS for PostgreSQL to Ready, and deletes it.
func TestPluginsOnKind(t *testing.T) {
	e := setup(t)
	dir := os.Getenv(pluginsDirEnv)
	if dir == "" {
		t.Skip("set " + pluginsDirEnv + " to a directory of the built plugins (localaws, eks, kind-aws)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Minute)
	defer cancel()
	rt, err := runtime.New(runtime.Options{
		Tool: "lca-e2e", Owner: e2eOwner, StateDir: filepath.Join(e.dir, "runtime-state"),
		Plugins: dirSource{dir: dir}, Stderr: os.Stderr, Env: e.vars,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() }) //nolint:errcheck // the test is over
	reg := backends.NewRegistry()
	if err = reg.AddEngine(backends.Entry{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	// The addresses as a backends file's plugins: name them.
	if err = rt.AddTo(ctx, reg, "localcloud-io/cluster/addon/localaws", "localcloud-io/cluster/addon/eks",
		"localcloud-io/cluster/provider/kind-aws"); err != nil {
		t.Fatalf("AddTo: %v", err)
	}
	plain := resolve(t, reg, "plain")

	t.Run("cluster", func(t *testing.T) {
		env, err := rt.Up(ctx, runtime.Backend{Resolved: plain, Name: scratchCluster, Addons: []runtime.AddonChoice{}})
		if err != nil {
			t.Fatalf("Up (the cluster): %v", err)
		}
		t.Cleanup(func() {
			dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
			defer dcancel()
			if derr := env.Down(dctx, runtime.Down{Delete: true}); derr != nil {
				t.Errorf("deleting %s: %v", scratchCluster, derr)
			}
		})
		// What a provider does for its own images; anywhere else the nodes
		// pull a release's.
		load := "docker save " + gatewayImage + " " + image + " | docker exec -i " + scratchCluster +
			"-control-plane ctr --namespace=k8s.io images import --digests --snapshotter=overlayfs -"
		//nolint:contextcheck // run bounds itself, as the package's other tests use it
		if code := e.run(t, 10*time.Minute, "sh", "-c", load); code != 0 {
			t.Fatalf("loading the images into the node: exit %d", code)
		}
		cfg, err := kpcluster.RESTConfig(ctx, env.Session)
		if err != nil {
			t.Fatal(err)
		}
		cs, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		dumpOnFailure(t, cs) //nolint:contextcheck // it dumps after the test, when ctx may be done

		localawsDone := t.Run("localaws", func(t *testing.T) { testLocalaws(ctx, t, rt, plain, cs) })
		eksDone := localawsDone && t.Run("eks", func(t *testing.T) { testEKS(ctx, t, rt, plain, cs) })
		soDone := eksDone && t.Run("services-only", func(t *testing.T) {
			testServicesOnly(ctx, t, rt, plain, resolve(t, reg, "shared"), env.Session, cfg, cs)
		})
		if !soDone {
			t.Fatal("the add-ons did not pass; not uninstalling them, so the dump shows them")
		}
		t.Run("uninstall", func(t *testing.T) { testUninstall(ctx, t, rt, plain, env.Session, cs) })
	})

	t.Run("kind-aws", func(t *testing.T) { testKindAWSProvider(ctx, t, rt, reg) })
}

func testLocalaws(
	ctx context.Context,
	t *testing.T,
	rt *runtime.Runtime,
	r *backends.Resolved,
	cs kubernetes.Interface,
) {
	t.Helper()
	env, err := rt.Up(ctx, runtime.Backend{Resolved: r, Name: scratchCluster, Addons: []runtime.AddonChoice{
		choice(t, r, "localaws"),
	}})
	if err != nil {
		t.Fatalf("Up with localaws: %v", err)
	}
	defer func() { _ = env.Close() }() //nolint:errcheck // nothing to remove
	gatewayLogOnFailure(ctx, t, cs)
	st := env.Addons["localaws"]
	wantEP := addon.Endpoint{Name: "gateway", Namespace: "localcloud-aws", Service: "gateway", Port: 4566}
	if !slices.Equal(env.Installed, []string{"localaws"}) || st == nil || !st.Installed || !st.Ready ||
		len(st.Endpoints) != 1 || st.Endpoints[0] != wantEP {
		t.Fatalf("installed %v, status %+v; want localaws installed and ready at %+v", env.Installed, st, wantEP)
	}
	out := env.Outputs["localaws"]
	if out == nil || out.Values["localaws.endpoint"] != "http://gateway.localcloud-aws.svc.cluster.local:4566" ||
		out.Services["rds"].Capabilities["rds"].Outputs == nil || len(out.Services) != 5 {
		t.Fatalf("outputs %+v", out)
	}
	ns, err := cs.CoreV1().Namespaces().Get(ctx, "localcloud-aws", metav1.GetOptions{})
	if err != nil || ns.Labels[kpcluster.OwnerLabel()] != e2eOwner {
		t.Fatalf("namespace localcloud-aws: %v, labels %v; want the owner's", err, ns.GetLabels())
	}

	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
		awsconfig.WithBaseEndpoint("http://127.0.0.1:4566"),
	)
	if err != nil {
		t.Fatal(err)
	}
	// Install waits for the gateway's health through the API server; the
	// host's path (kind's port mapping, then the NodePort) can still reset a
	// connection for a moment after, so wait for it here, never in a case.
	eventually(t, time.Minute, "the gateway's health at 127.0.0.1:4566", func() (bool, error) {
		return gatewayHealthy(ctx, "http://127.0.0.1:4566")
	})
	t.Run("s3", func(t *testing.T) {
		c := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
		if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("lca-e2e")}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("lca-e2e"), Key: aws.String("k"), Body: strings.NewReader("from the runner"),
		}); err != nil {
			t.Fatal(err)
		}
		got, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("lca-e2e"), Key: aws.String("k")})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = got.Body.Close() }()                           //nolint:errcheck // read below
		if b, _ := io.ReadAll(got.Body); string(b) != "from the runner" { //nolint:errcheck // compared
			t.Errorf("GetObject: %q", b)
		}
	})
	t.Run("sqs", func(t *testing.T) {
		c := sqs.NewFromConfig(cfg)
		q, err := c.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("lca-e2e")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.SendMessage(
			ctx,
			&sqs.SendMessageInput{QueueUrl: q.QueueUrl, MessageBody: aws.String("hello")},
		); err != nil {
			t.Fatal(err)
		}
		got, err := c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: q.QueueUrl, WaitTimeSeconds: 5})
		if err != nil || len(got.Messages) != 1 || aws.ToString(got.Messages[0].Body) != "hello" {
			t.Errorf("ReceiveMessage: %+v, %v", got, err)
		}
	})
	t.Run("engines", func(t *testing.T) {
		t.Run("rds-postgres", func(t *testing.T) {
			t.Parallel()
			testEnginePostgres(ctx, t, rds.NewFromConfig(cfg), cs)
		})
		t.Run("elasticache-valkey", func(t *testing.T) {
			t.Parallel()
			testEngineValkey(ctx, t, elasticache.NewFromConfig(cfg), cs)
		})
		t.Run("msk-kafka", func(t *testing.T) {
			t.Parallel()
			testEngineKafka(ctx, t, kafka.NewFromConfig(cfg), cs)
		})
	})
}

// hostAddress is where the engines' host pool publishes host:port, from
// the driver's state Secret beside the gateway.
func hostAddress(ctx context.Context, cs kubernetes.Interface, hostPort string) (string, error) {
	s, err := cs.CoreV1().Secrets("localcloud-aws").Get(ctx, "localcloud-aws-engines", metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	var recs map[string]struct {
		Ports []struct {
			Name    string `json:"name"`
			Address string `json:"address"`
			Port    int32  `json:"port"`
		} `json:"ports"`
	}
	if err = json.Unmarshal(s.Data["engines.json"], &recs); err != nil {
		return "", err
	}
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", err
	}
	for _, r := range recs {
		for _, p := range r.Ports {
			if p.Name == host && strconv.Itoa(int(p.Port)) == port && p.Address != "" {
				return p.Address, nil
			}
		}
	}
	return "", fmt.Errorf("no host address for %s yet", hostPort)
}

// A Postgres instance becomes available, answers a startup message from
// the runner through its host port (over TLS, as RDS's does), and is
// deleted.
func testEnginePostgres(ctx context.Context, t *testing.T, c *rds.Client, cs kubernetes.Interface) {
	t.Helper()
	const id = "lca-e2e-pg"
	if _, err := c.CreateDBInstance(ctx, &rds.CreateDBInstanceInput{
		DBInstanceIdentifier: aws.String(id), DBInstanceClass: aws.String("db.t3.micro"),
		Engine: aws.String("postgres"), EngineVersion: aws.String("17"),
		MasterUsername: aws.String("app"), MasterUserPassword: aws.String("s3cret-pass"), DBName: aws.String("orders"),
		AllocatedStorage: aws.Int32(20),
	}); err != nil {
		t.Fatal(err)
	}
	var endpoint string
	eventually(t, 10*time.Minute, "the instance available", func() (bool, error) {
		out, err := c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String(id)})
		if err != nil {
			return false, err
		}
		in := out.DBInstances[0]
		if aws.ToString(in.DBInstanceStatus) != "available" || in.Endpoint == nil {
			return false, gaveUp(aws.ToString(in.DBInstanceStatus))
		}
		endpoint = net.JoinHostPort(aws.ToString(in.Endpoint.Address), strconv.Itoa(int(aws.ToInt32(in.Endpoint.Port))))
		return true, nil
	})
	var addr string
	eventually(t, time.Minute, "the instance's host address", func() (bool, error) {
		a, err := hostAddress(ctx, cs, endpoint)
		addr = a
		return err == nil, err
	})
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("host address %s for %s", addr, endpoint)
	}
	// Available is the engine's readiness in the cluster; the node programs
	// its NodePort a moment later, and until then the host's port resets.
	eventually(t, 2*time.Minute, "postgres answering at "+addr, func() (bool, error) {
		return sslRequestAnswered(ctx, addr)
	})
	auth := postgresStartup(ctx, t, addr)
	t.Logf("postgres %s at %s asks for authentication %d", endpoint, addr, auth)

	if _, err := c.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{
		DBInstanceIdentifier: aws.String(id), SkipFinalSnapshot: aws.Bool(true),
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 3*time.Minute, "the instance deleted", func() (bool, error) {
		_, err := c.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String(id)})
		return errorCode(err) == "DBInstanceNotFound", err
	})
}

// gatewayHealthy is whether the gateway at base answers its health check
// three times in a row, so one lucky connection is not taken for a settled
// path.
func gatewayHealthy(ctx context.Context, base string) (bool, error) {
	for range 3 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_localaws/health", http.NoBody)
		if err != nil {
			return false, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false, err
		}
		_ = resp.Body.Close() //nolint:errcheck // only the status is read
		if resp.StatusCode != http.StatusOK {
			return false, fmt.Errorf("health: %s", resp.Status)
		}
	}
	return true, nil
}

// postgresStartup asks for TLS, takes it when offered, sends a startup
// message for app/orders and returns the authentication request's code.
// sslRequestAnswered is whether a server at addr answers Postgres's
// SSLRequest.
func sslRequestAnswered(ctx context.Context, addr string) (bool, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }() //nolint:errcheck // only a probe
	if err = conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return false, err
	}
	if _, err = conn.Write(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 8), 80877103)); err != nil {
		return false, err
	}
	var yes [1]byte
	if _, err = io.ReadFull(conn, yes[:]); err != nil {
		return false, err
	}
	return yes[0] == 'S' || yes[0] == 'N', fmt.Errorf("SSLRequest answered %q", yes)
}

func postgresStartup(ctx context.Context, t *testing.T, addr string) uint32 {
	t.Helper()
	conn := dial(ctx, t, addr)
	// SSLRequest: only a Postgres server answers it with S or N.
	if _, err := conn.Write(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 8), 80877103)); err != nil {
		t.Fatal(err)
	}
	var yes [1]byte
	if _, err := io.ReadFull(conn, yes[:]); err != nil {
		t.Fatal(err)
	}
	var rw io.ReadWriter = conn
	switch yes[0] {
	case 'S':
		// The instance's CA lives in the cluster; the handshake, not the
		// chain, is what this proves.
		tc := tls.Client(
			conn,
			&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
		) //nolint:gosec // see above
		if err := tc.Handshake(); err != nil {
			t.Fatalf("TLS: %v", err)
		}
		rw = tc
	case 'N':
	default:
		t.Fatalf("SSLRequest answered %q: not a Postgres server", yes)
	}
	var body []byte
	body = binary.BigEndian.AppendUint32(body, 196608)
	for _, s := range []string{"user", "app", "database", "orders", ""} {
		body = append(append(body, s...), 0)
	}
	msg := append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)), body...) //nolint:gosec // a few bytes
	if _, err := rw.Write(msg); err != nil {
		t.Fatal(err)
	}
	var head [9]byte
	if _, err := io.ReadFull(rw, head[:]); err != nil {
		t.Fatal(err)
	}
	if head[0] != 'R' {
		t.Fatalf("startup answered %q", head)
	}
	return binary.BigEndian.Uint32(head[5:])
}

// A Valkey primary becomes available and answers PING from the runner
// through its host port; deleted, it is gone.
func testEngineValkey(ctx context.Context, t *testing.T, c *elasticache.Client, cs kubernetes.Interface) {
	t.Helper()
	const id = "lca-e2e-cache"
	if _, err := c.CreateReplicationGroup(ctx, &elasticache.CreateReplicationGroupInput{
		ReplicationGroupId: aws.String(id), ReplicationGroupDescription: aws.String("e2e"),
		Engine: aws.String("valkey"), EngineVersion: aws.String("8.0"), NumCacheClusters: aws.Int32(1),
	}); err != nil {
		t.Fatal(err)
	}
	var primary string
	eventually(t, 10*time.Minute, "the group available", func() (bool, error) {
		out, err := c.DescribeReplicationGroups(ctx, &elasticache.DescribeReplicationGroupsInput{
			ReplicationGroupId: aws.String(id),
		})
		if err != nil {
			return false, err
		}
		g := out.ReplicationGroups[0]
		if aws.ToString(g.Status) != "available" || len(g.NodeGroups) == 0 || g.NodeGroups[0].PrimaryEndpoint == nil {
			return false, gaveUp(aws.ToString(g.Status))
		}
		p := g.NodeGroups[0].PrimaryEndpoint
		primary = net.JoinHostPort(aws.ToString(p.Address), strconv.Itoa(int(aws.ToInt32(p.Port))))
		return true, nil
	})
	var addr string
	eventually(t, time.Minute, "the primary's host address", func() (bool, error) {
		a, err := hostAddress(ctx, cs, primary)
		addr = a
		return err == nil, err
	})
	// Available is the engine's readiness in the cluster; the host's path
	// through the NodePort can trail it by a moment.
	eventually(t, 2*time.Minute, "PING "+primary+" at "+addr, func() (bool, error) {
		got, err := redisCommand(ctx, addr, "PING")
		if err != nil {
			return false, err
		}
		return got == "+PONG", fmt.Errorf("answered %q", got)
	})
	t.Logf("valkey %s at %s answers PING", primary, addr)

	if _, err := c.DeleteReplicationGroup(ctx, &elasticache.DeleteReplicationGroupInput{
		ReplicationGroupId: aws.String(id),
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 3*time.Minute, "the group deleted", func() (bool, error) {
		_, err := c.DescribeReplicationGroups(ctx, &elasticache.DescribeReplicationGroupsInput{
			ReplicationGroupId: aws.String(id),
		})
		return errorCode(err) == "ReplicationGroupNotFoundFault", err
	})
}

// An MSK cluster becomes ACTIVE, and a Job in the cluster produces a record
// through the AWS broker names and consumes it back (a client on the host
// could not resolve them; docs/eks/engines.md). Two brokers: MSK takes two
// or three client subnets and a multiple of them, so one is refused.
func testEngineKafka(ctx context.Context, t *testing.T, c *kafka.Client, cs kubernetes.Interface) {
	t.Helper()
	created, err := c.CreateCluster(ctx, &kafka.CreateClusterInput{
		ClusterName: aws.String("lca-e2e-orders"), KafkaVersion: aws.String("3.9.x"), NumberOfBrokerNodes: aws.Int32(2),
		BrokerNodeGroupInfo: &kafkatypes.BrokerNodeGroupInfo{
			InstanceType: aws.String("kafka.m5.large"), ClientSubnets: []string{"subnet-a", "subnet-b"},
		},
		EncryptionInfo: &kafkatypes.EncryptionInfo{EncryptionInTransit: &kafkatypes.EncryptionInTransit{
			ClientBroker: kafkatypes.ClientBrokerPlaintext,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	arn := created.ClusterArn
	eventually(t, 12*time.Minute, "the cluster ACTIVE", func() (bool, error) {
		out, derr := c.DescribeCluster(ctx, &kafka.DescribeClusterInput{ClusterArn: arn})
		if derr != nil {
			return false, derr
		}
		return out.ClusterInfo.State == kafkatypes.ClusterStateActive, gaveUp(string(out.ClusterInfo.State))
	})
	b, err := c.GetBootstrapBrokers(ctx, &kafka.GetBootstrapBrokersInput{ClusterArn: arn})
	if err != nil {
		t.Fatal(err)
	}
	brokers := aws.ToString(b.BootstrapBrokerString)
	if n := len(strings.Split(brokers, ",")); n != 2 || !strings.Contains(brokers, ".kafka.") {
		t.Fatalf("bootstrap brokers %q: want two AWS broker names", brokers)
	}
	const bin = "/opt/kafka/bin/"
	script := `set -e
B="` + brokers + `"
` + bin + `kafka-topics.sh --bootstrap-server "$B" --create --if-not-exists --topic e2e --partitions 1 --replication-factor 2
echo order-1 | ` + bin + `kafka-console-producer.sh --bootstrap-server "$B" --topic e2e
` + bin + `kafka-console-consumer.sh --bootstrap-server "$B" --topic e2e --from-beginning --max-messages 1 --timeout-ms 120000
`
	logs := runJob(ctx, t, cs, "default", "lca-e2e-kafka", "apache/kafka:3.9.2", "", script, 6*time.Minute)
	if !strings.Contains(logs, "order-1") {
		t.Fatalf("the Job did not consume the record it produced:\n%s", logs)
	}
	t.Logf("kafka %s: a Job in the cluster produced and consumed one record", brokers)

	if _, err := c.DeleteCluster(ctx, &kafka.DeleteClusterInput{ClusterArn: arn}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 3*time.Minute, "the cluster deleted", func() (bool, error) {
		_, err := c.DescribeCluster(ctx, &kafka.DescribeClusterInput{ClusterArn: arn})
		return errorCode(err) == "NotFoundException", err
	})
}

// runJob runs script with sh in a Job of one pod (as serviceAccount, when
// set), waits for it to finish, deletes it and returns the pod's log. A
// failed Job fails the test with its log.
func runJob(ctx context.Context, t *testing.T, cs kubernetes.Interface, ns, name, img, serviceAccount, script string,
	within time.Duration,
) string {
	t.Helper()
	zero := int32(0)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: batchv1.JobSpec{BackoffLimit: &zero, Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"lca-e2e-job": name}},
			Spec: corev1.PodSpec{
				RestartPolicy: corev1.RestartPolicyNever, ServiceAccountName: serviceAccount,
				Containers: []corev1.Container{{
					Name: "run", Image: img, ImagePullPolicy: corev1.PullIfNotPresent,
					Command: []string{"/bin/sh", "-c", script},
				}},
			},
		}},
	}
	if _, err := cs.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		bg := metav1.DeletePropagationBackground
		del := metav1.DeleteOptions{PropagationPolicy: &bg}
		if err := cs.BatchV1().Jobs(ns).Delete(context.WithoutCancel(ctx), name, del); err != nil {
			t.Logf("deleting Job %s/%s: %v", ns, name, err)
		}
	}()
	var done, failed bool
	deadline := time.Now().Add(within)
	for !done && time.Now().Before(deadline) {
		j, err := cs.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		done, failed = j.Status.Succeeded > 0 || j.Status.Failed > 0, j.Status.Failed > 0
		if !done {
			time.Sleep(3 * time.Second)
		}
	}
	logs := jobLogs(ctx, cs, ns, name)
	switch {
	case !done:
		t.Fatalf("Job %s/%s did not finish within %s:\n%s", ns, name, within, logs)
	case failed:
		t.Fatalf("Job %s/%s failed:\n%s", ns, name, logs)
	}
	return logs
}

func jobLogs(ctx context.Context, cs kubernetes.Interface, ns, name string) string {
	pods, err := cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "lca-e2e-job=" + name})
	if err != nil || len(pods.Items) == 0 {
		return fmt.Sprintf("(no pod: %v)", err)
	}
	b, err := cs.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if err != nil {
		return fmt.Sprintf("(no log: %v)", err)
	}
	return string(b)
}

func testEKS(ctx context.Context, t *testing.T, rt *runtime.Runtime, r *backends.Resolved, cs kubernetes.Interface) {
	t.Helper()
	env, err := rt.Up(ctx, runtime.Backend{Resolved: r, Name: scratchCluster, Addons: []runtime.AddonChoice{
		choice(t, r, "eks"),
	}})
	if err != nil {
		t.Fatalf("Up with eks: %v", err)
	}
	defer func() { _ = env.Close() }() //nolint:errcheck // nothing to remove
	if st := env.Addons["eks"]; !slices.Equal(env.Installed, []string{"eks"}) || st == nil || !st.Installed {
		t.Fatalf("installed %v, status %+v; want eks installed", env.Installed, st)
	}
	// Install returns once the objects are applied; the data services'
	// engines become ready after, and Status says when.
	a, err := rt.Addon(ctx, "eks")
	if err != nil {
		t.Fatal(err)
	}
	opened, err := a.Open(ctx, choice(t, r, "eks").Value, rt.Settings())
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 8*time.Minute, "the eks add-on ready", func() (bool, error) {
		st, serr := opened.Status(ctx, env.Session)
		if serr != nil {
			return false, serr
		}
		return st.Ready, fmt.Errorf("status %+v", st)
	})

	t.Run("pod-identity-ready", func(t *testing.T) {
		hooks, err := cs.AdmissionregistrationV1().MutatingWebhookConfigurations().List(ctx, metav1.ListOptions{
			LabelSelector: "app.kubernetes.io/managed-by=kind-aws",
		})
		if err != nil || len(hooks.Items) == 0 {
			t.Errorf("the Pod Identity webhook: %d configurations (%v)", len(hooks.Items), err)
		}
		dss, err := cs.AppsV1().DaemonSets("kind-aws").List(ctx, metav1.ListOptions{})
		if err != nil || len(dss.Items) == 0 {
			t.Fatalf("the Pod Identity agent: %d DaemonSets (%v)", len(dss.Items), err)
		}
		for _, d := range dss.Items {
			if d.Status.NumberReady < d.Status.DesiredNumberScheduled || d.Status.DesiredNumberScheduled == 0 {
				t.Errorf("DaemonSet kind-aws/%s: %d of %d ready", d.Name, d.Status.NumberReady, d.Status.DesiredNumberScheduled)
			}
		}
	})

	out := env.Outputs["eks"]
	t.Run("outputs", func(t *testing.T) { eksOutputsMatchTheGolden(t, out) })
	if out == nil {
		t.FailNow()
	}

	t.Run("pod-reaches-sts-and-s3", func(t *testing.T) {
		script := `set -e
aws configure set default.s3.addressing_style path
aws sts get-caller-identity --output text --query Arn
echo from-a-pod > /tmp/o
aws s3 cp /tmp/o s3://e2e-bucket/o
aws s3 cp s3://e2e-bucket/o -
`
		logs := runJob(ctx, t, cs, "shop", "lca-e2e-identity", "amazon/aws-cli:2.22.0", "app", script, 6*time.Minute)
		if !strings.Contains(logs, ":assumed-role/app/") || !strings.Contains(logs, "from-a-pod") {
			t.Errorf("the associated pod's STS identity and S3 round trip:\n%s", logs)
		}
	})

	t.Run("pod-reaches-rds", func(t *testing.T) {
		rdsOut := out.Services["rds/orders-db"]
		secret := rdsOut.Secrets["password"]
		host, port, user := rdsOut.Outputs["host"], rdsOut.Outputs["port"], rdsOut.Outputs["user"]
		pw, err := cs.CoreV1().Secrets(secret.Namespace).Get(ctx, secret.Name, metav1.GetOptions{})
		if err != nil || len(secret.Keys) == 0 || len(pw.Data[secret.Keys[0]]) == 0 {
			t.Fatalf("the password the outputs point at (%+v): %v", secret, err)
		}
		script := `export PGPASSWORD='` + string(pw.Data[secret.Keys[0]]) + `'
for i in $(seq 60); do
  if psql -h ` + host + ` -p ` + port + ` -U ` + user + ` -d orders -tAc 'select 40+2'; then exit 0; fi
  sleep 3
done
exit 1
`
		logs := runJob(ctx, t, cs, "shop", "lca-e2e-rds", "postgres:17.12", "", script, 6*time.Minute)
		if !strings.Contains(logs, "42") {
			t.Errorf("psql from a pod to %s:%s:\n%s", host, port, logs)
		}
	})
}

// eksOutputsMatchTheGolden checks the outputs have the services add-on's
// shape, which testdata/services-outputs.golden.json pins: the same prefix,
// value names and service entries as the golden's postgres instance and
// bucket.
func eksOutputsMatchTheGolden(t *testing.T, out *addon.Outputs) {
	t.Helper()
	if out == nil {
		t.Fatal("the eks add-on offered no outputs")
	}
	b, err := os.ReadFile("../testdata/services-outputs.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden addon.Outputs
	if err = json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	if out.Prefix != golden.Prefix {
		t.Errorf("prefix %q, want %q", out.Prefix, golden.Prefix)
	}
	for _, k := range []string{
		"KIND_AWS_RDS_ORDERS_DB_ENDPOINT", "KIND_AWS_RDS_ORDERS_DB_PORT", "KIND_AWS_S3_ENDPOINT",
	} {
		if _, ok := golden.Values[k]; !ok {
			t.Fatalf("the golden has no %s", k)
		}
		if out.Values[k] == "" {
			t.Errorf("value %s missing: %v", k, out.Values)
		}
	}
	if out.Values["KIND_AWS_S3_E2E_BUCKET_NAME"] != "e2e-bucket" ||
		!strings.HasPrefix(out.Values["KIND_AWS_S3_ENDPOINT"], "http://s3.shop.svc.cluster.local:") {
		t.Errorf("S3 values %v", out.Values)
	}
	got, want := out.Services["rds/orders-db"], golden.Services["rds/orders-db"]
	gotCaps, wantCaps := mustJSON(t, got.Capabilities), mustJSON(t, want.Capabilities)
	if gotCaps != wantCaps {
		t.Errorf("rds/orders-db capabilities %s, want the golden's %s", gotCaps, wantCaps)
	}
	if !slices.Equal(sortedKeys(got.Outputs), sortedKeys(want.Outputs)) || got.Outputs["user"] != "app" ||
		got.Outputs["port"] != "5432" || got.Outputs["database"] != "orders" {
		t.Errorf("rds/orders-db outputs %v, want the golden's keys %v", got.Outputs, sortedKeys(want.Outputs))
	}
	ws, gs := want.Secrets["password"], got.Secrets["password"]
	if gs.Namespace != "shop" || gs.Name != ws.Name || !slices.Equal(gs.Keys, ws.Keys) {
		t.Errorf("rds/orders-db password %+v, want the golden's %+v in shop", gs, ws)
	}
	if len(out.Services) != 1 {
		t.Errorf(
			"services %v, want rds/orders-db alone (an S3 bucket is a value, as in the golden)",
			sortedKeys(out.Services),
		)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// testUninstall removes both add-ons through their plugins, localaws first
// (the eks cluster add-ons refuse while another services instance, the
// engines', remains), and checks that nothing either made is left.
func testUninstall(ctx context.Context, t *testing.T, rt *runtime.Runtime, r *backends.Resolved, s kpcluster.Session,
	cs kubernetes.Interface,
) {
	t.Helper()
	for _, name := range []string{"localaws", "eks"} {
		c := choice(t, r, name)
		d, err := rt.Addon(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		a, err := d.Open(ctx, c.Value, rt.Settings())
		if err != nil {
			t.Fatal(err)
		}
		var last error
		for range 20 {
			if last = a.Uninstall(ctx, s); last == nil || !strings.Contains(last.Error(), "instances remain") {
				break
			}
			time.Sleep(5 * time.Second)
		}
		if last != nil {
			t.Fatalf("uninstalling %s: %v", name, last)
		}
		if st, err := a.Status(ctx, s); err != nil || st.Installed {
			t.Errorf("%s after Uninstall: %+v, %v", name, st, err)
		}
	}

	gone := []string{"localcloud-aws", "localcloud-aws-engines", "shop"}
	eventually(t, 5*time.Minute, "the add-ons' namespaces gone", func() (bool, error) {
		for _, ns := range gone {
			if _, err := cs.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("namespace %s: %w", ns, err)
			}
		}
		return true, nil
	})
	owned := metav1.ListOptions{LabelSelector: kpcluster.OwnerLabel() + "=" + e2eOwner}
	engines := metav1.ListOptions{LabelSelector: "app.kubernetes.io/part-of=localcloud-aws-engines"}
	var left []string
	for _, sel := range []metav1.ListOptions{owned, engines} {
		if l, err := cs.CoreV1().Namespaces().List(ctx, sel); err != nil || len(l.Items) > 0 {
			left = append(left, fmt.Sprintf("namespaces %d (%v)", len(l.Items), err))
		}
		if l, err := cs.CoreV1().Services("").List(ctx, sel); err != nil || len(l.Items) > 0 {
			left = append(left, fmt.Sprintf("services %d (%v)", len(l.Items), err))
		}
		if l, err := cs.AppsV1().Deployments("").List(ctx, sel); err != nil || len(l.Items) > 0 {
			left = append(left, fmt.Sprintf("deployments %d (%v)", len(l.Items), err))
		}
		if l, err := cs.CoreV1().Secrets("").List(ctx, sel); err != nil || len(l.Items) > 0 {
			left = append(left, fmt.Sprintf("secrets %d (%v)", len(l.Items), err))
		}
		if l, err := cs.CoreV1().ServiceAccounts("").List(ctx, sel); err != nil || len(l.Items) > 0 {
			left = append(left, fmt.Sprintf("service accounts %d (%v)", len(l.Items), err))
		}
		if l, err := cs.RbacV1().Roles("").List(ctx, sel); err != nil || len(l.Items) > 0 {
			left = append(left, fmt.Sprintf("roles %d (%v)", len(l.Items), err))
		}
		if l, err := cs.RbacV1().RoleBindings("").List(ctx, sel); err != nil || len(l.Items) > 0 {
			left = append(left, fmt.Sprintf("role bindings %d (%v)", len(l.Items), err))
		}
	}
	if left != nil {
		t.Errorf("left with the localaws owner's or the engines' label: %s", strings.Join(left, ", "))
	}
	// And nothing of the eks add-on's (kind-aws's labels and namespaces,
	// cert-manager included, which both installed with kind-aws's field
	// manager).
	leftovers(ctx, t, cs)
}

// testKindAWSProvider makes a scratch cluster with provider: kind-aws, from
// its plugin, checks its EKS-shaped add-ons answer, and deletes it.
func testKindAWSProvider(ctx context.Context, t *testing.T, rt *runtime.Runtime, reg *backends.Registry) {
	t.Helper()
	r := resolve(t, reg, "kind-aws")
	if r.Provider.Value != "kind-aws" {
		t.Fatalf("provider %q, want kind-aws", r.Provider.Value)
	}
	env, err := rt.Up(ctx, runtime.Backend{Resolved: r, Name: scratchKindAWS, Addons: []runtime.AddonChoice{}})
	deleted := false
	t.Cleanup(func() {
		if deleted || env == nil {
			return
		}
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer dcancel()
		if derr := env.Down(dctx, runtime.Down{Delete: true}); derr != nil {
			t.Errorf("deleting %s: %v", scratchKindAWS, derr)
		}
	})
	if err != nil {
		t.Fatalf("Up with provider kind-aws: %v", err)
	}
	if env.Info.Provider != "kind-aws" || !env.Info.Created {
		t.Errorf("info %+v, want a cluster kind-aws created", env.Info)
	}
	cfg, err := kpcluster.RESTConfig(ctx, env.Session)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dumpOnFailure(t, cs) //nolint:contextcheck // it dumps after the test, when ctx may be done
	if _, err = cs.CoreV1().Secrets("kind-aws").Get(ctx, "kind-aws-config", metav1.GetOptions{}); err != nil {
		t.Errorf("the cluster add-ons' record: %v", err)
	}
	// Ensure returns once the add-ons are applied; their pods start after.
	// A default kind-aws.yml's add-ons (metrics-server among them) are in
	// kube-system; kind-aws's namespace holds those a config turns on.
	ready := false
	for wait := time.Now().Add(5 * time.Minute); !ready && time.Now().Before(wait); time.Sleep(3 * time.Second) {
		if ready, err = allReady(ctx, cs, "kube-system"); err != nil {
			t.Logf("kube-system's workloads: %v", err)
		}
		if ms, merr := cs.AppsV1().Deployments("kube-system").Get(ctx, "metrics-server", metav1.GetOptions{}); merr != nil {
			ready = false
		} else if ms.Status.ReadyReplicas == 0 {
			ready = false
		}
		if ready {
			ready, err = allReadyOrNone(ctx, cs, "kind-aws")
		}
	}
	if !ready {
		logNotReady(ctx, t, cs, "kube-system")
		logNotReady(ctx, t, cs, "kind-aws")
		t.Errorf("kind-aws's add-ons are not ready within 5m (%v)", err)
	}

	// The backend has clusterOnly, as kind-compose passes it, and no ALB:
	// nothing in the cluster's file needs the CA, and the provider installs
	// cert-manager anyway, so servicesOnly finds it.
	cmReady := t.Run("cert-manager-ready", func(t *testing.T) { certManagerReadyAndKindAWSs(ctx, t, cs) })
	if cmReady {
		t.Run("services-only-rds-postgres", func(t *testing.T) { testProviderServicesOnly(ctx, t, rt, r) })
	}

	err = env.Down(ctx, runtime.Down{Delete: true})
	deleted = true
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	p, err := rt.Provider(ctx, "kind-aws")
	if err != nil {
		t.Fatal(err)
	}
	prov, err := p.Open(ctx, r.ProviderOptions.Value, rt.Settings())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = prov.Lookup(ctx, kpcluster.Ref{Name: scratchKindAWS}); !errors.Is(err, kpcluster.ErrNotFound) {
		t.Errorf("Lookup after Delete: %v, want ErrNotFound", err)
	}
}

// certManagerReadyAndKindAWSs waits for cert-manager's three Deployments to
// be ready, and checks they were applied with kind-aws's field manager: what
// lets kind-aws's uninstall remove them, and nothing else's.
func certManagerReadyAndKindAWSs(ctx context.Context, t *testing.T, cs kubernetes.Interface) {
	t.Helper()
	names := []string{"cert-manager", "cert-manager-webhook", "cert-manager-cainjector"}
	eventually(t, 5*time.Minute, "cert-manager ready", func() (bool, error) {
		for _, n := range names {
			d, err := cs.AppsV1().Deployments("cert-manager").Get(ctx, n, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			if d.Status.ReadyReplicas == 0 {
				return false, fmt.Errorf("deployment cert-manager/%s: no ready replicas", n)
			}
		}
		return true, nil
	})
	for _, n := range names {
		d, err := cs.AppsV1().Deployments("cert-manager").Get(ctx, n, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		applied := slices.ContainsFunc(d.ManagedFields, func(m metav1.ManagedFieldsEntry) bool {
			return m.Manager == "kind-aws" && m.Operation == metav1.ManagedFieldsOperationApply
		})
		if !applied {
			t.Errorf("deployment cert-manager/%s was not applied by kind-aws's field manager", n)
		}
	}
}

// testProviderServicesOnly installs the backend's eks add-on, servicesOnly
// with an RDS for PostgreSQL (which serves TLS, from a CA cert-manager
// issues), on the provider's cluster: it is not refused, and reaches Ready.
func testProviderServicesOnly(ctx context.Context, t *testing.T, rt *runtime.Runtime, r *backends.Resolved) {
	t.Helper()
	eks := choice(t, r, "eks")
	env, err := rt.Up(ctx, runtime.Backend{Resolved: r, Name: scratchKindAWS, Addons: []runtime.AddonChoice{eks}})
	if err != nil {
		t.Fatalf("Up with eks (servicesOnly, RDS for PostgreSQL): %v", err)
	}
	defer func() { _ = env.Close() }() //nolint:errcheck // the cluster is deleted after
	if env.Info.Created {
		t.Errorf("info %+v: the second Up created the cluster again", env.Info)
	}
	if st := env.Addons["eks"]; !slices.Equal(env.Installed, []string{"eks"}) || st == nil || !st.Installed {
		t.Fatalf("installed %v, status %+v; want eks installed", env.Installed, st)
	}
	a, err := rt.Addon(ctx, "eks")
	if err != nil {
		t.Fatal(err)
	}
	opened, err := a.Open(ctx, eks.Value, rt.Settings())
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 8*time.Minute, "the servicesOnly eks add-on ready", func() (bool, error) {
		st, serr := opened.Status(ctx, env.Session)
		if serr != nil {
			return false, serr
		}
		return st.Ready, fmt.Errorf("status %+v", st)
	})
	if out := env.Outputs["eks"]; out == nil {
		t.Error("the servicesOnly eks add-on has no outputs")
	}
}

// allReady reports whether every Deployment and DaemonSet in ns is ready,
// and there is one.
func allReady(ctx context.Context, cs kubernetes.Interface, ns string) (bool, error) {
	deps, err := cs.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	dss, err := cs.AppsV1().DaemonSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	for _, d := range deps.Items {
		if d.Spec.Replicas != nil && d.Status.ReadyReplicas < *d.Spec.Replicas {
			return false, nil
		}
	}
	for _, d := range dss.Items {
		if d.Status.NumberReady < d.Status.DesiredNumberScheduled {
			return false, nil
		}
	}
	return len(deps.Items)+len(dss.Items) > 0, nil
}

// allReadyOrNone is allReady, true for a namespace with no workloads.
func allReadyOrNone(ctx context.Context, cs kubernetes.Interface, ns string) (bool, error) {
	ok, err := allReady(ctx, cs, ns)
	if err != nil || ok {
		return ok, err
	}
	deps, err := cs.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	dss, err := cs.AppsV1().DaemonSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	return len(deps.Items)+len(dss.Items) == 0, nil
}

// logNotReady logs ns's pods that are not ready and its warnings, while the
// cluster is still there to ask.
func logNotReady(ctx context.Context, t *testing.T, cs kubernetes.Interface, ns string) {
	t.Helper()
	if deps, err := cs.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{}); err == nil {
		for _, d := range deps.Items {
			t.Logf("Deployment %s/%s: %d ready, %d replicas", ns, d.Name, d.Status.ReadyReplicas, d.Status.Replicas)
		}
	}
	if dss, err := cs.AppsV1().DaemonSets(ns).List(ctx, metav1.ListOptions{}); err == nil {
		for _, d := range dss.Items {
			t.Logf("DaemonSet %s/%s: %d of %d ready", ns, d.Name, d.Status.NumberReady, d.Status.DesiredNumberScheduled)
		}
	}
	pods, err := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Logf("pods: %v", err)
		return
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if podReady(p) {
			continue
		}
		t.Logf("pod %s/%s: %s %s", p.Namespace, p.Name, p.Status.Phase, p.Status.Message)
		for _, c := range p.Status.ContainerStatuses {
			t.Logf("  container %s: ready=%t restarts=%d state=%+v", c.Name, c.Ready, c.RestartCount, c.State)
		}
	}
	evs, err := cs.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"})
	if err != nil {
		return
	}
	for _, ev := range evs.Items {
		t.Logf("warning %s/%s %s: %s", ns, ev.InvolvedObject.Name, ev.Reason, ev.Message)
	}
}

// gatewayLogOnFailure logs the gateway's log and the engines' namespace
// when t fails: the gateway is ready while an engine fails, so the general
// dump, of pods that are not ready, leaves out why.
func gatewayLogOnFailure(ctx context.Context, t *testing.T, cs kubernetes.Interface) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		pods, err := cs.CoreV1().Pods("localcloud-aws").List(lctx, metav1.ListOptions{})
		if err != nil {
			t.Logf("the gateway's pods: %v", err)
			return
		}
		tail := int64(200)
		for i := range pods.Items {
			b, lerr := cs.CoreV1().Pods("localcloud-aws").GetLogs(pods.Items[i].Name, &corev1.PodLogOptions{
				TailLines: &tail,
			}).DoRaw(lctx)
			t.Logf("gateway pod %s's log (%v):\n%s", pods.Items[i].Name, lerr, b)
		}
		for _, ns := range []string{"localcloud-aws-engines", "cert-manager"} {
			list, lerr := cs.CoreV1().Pods(ns).List(lctx, metav1.ListOptions{})
			if lerr != nil {
				t.Logf("pods in %s: %v", ns, lerr)
				continue
			}
			for i := range list.Items {
				p := &list.Items[i]
				t.Logf("pod %s/%s: %s ready=%t", ns, p.Name, p.Status.Phase, podReady(p))
			}
			evs, eerr := cs.CoreV1().Events(ns).List(lctx, metav1.ListOptions{})
			if eerr != nil {
				continue
			}
			for _, ev := range evs.Items {
				t.Logf("event %s %s/%s %s: %s", ns, ev.InvolvedObject.Kind, ev.InvolvedObject.Name, ev.Reason, ev.Message)
			}
		}
	})
}

// errGaveUp is a state eventually stops waiting at: an engine whose status
// says it failed will not become available.
var errGaveUp = errors.New("gave up")

// gaveUp is errGaveUp for a failed status, so the test stops at once.
func gaveUp(status string) error {
	switch strings.ToLower(status) {
	case "failed", "create-failed", "incompatible-parameters", "incompatible-network":
		return fmt.Errorf("%w: status %s", errGaveUp, status)
	}
	return fmt.Errorf("status %s", status)
}

func eventually(t *testing.T, within time.Duration, what string, f func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(within)
	var last error
	for time.Now().Before(deadline) {
		done, err := f()
		if done {
			return
		}
		if errors.Is(err, errGaveUp) {
			t.Fatalf("%s: %v", what, err)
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

func dial(ctx context.Context, t *testing.T, addr string) net.Conn {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })                 //nolint:errcheck // a test connection
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second)) //nolint:errcheck // reads fail on their own
	return conn
}

// redisCommand sends one command and returns the reply's first line.
func redisCommand(ctx context.Context, addr string, args ...string) (string, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }() //nolint:errcheck // read is done
	if err = conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return "", err
	}
	cmd := fmt.Sprintf("*%d\r\n", len(args))
	for _, a := range args {
		cmd += fmt.Sprintf("$%d\r\n%s\r\n", len(a), a)
	}
	if _, err = io.WriteString(conn, cmd); err != nil {
		return "", err
	}
	var line []byte
	buf := make([]byte, 1)
	for {
		if _, err = conn.Read(buf); err != nil {
			return "", err
		}
		if buf[0] == '\n' {
			break
		}
		line = append(line, buf[0])
	}
	return strings.TrimRight(string(line), "\r"), nil
}
