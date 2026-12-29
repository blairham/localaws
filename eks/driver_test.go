// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"

	"github.com/localcloud-io/localcloud-aws/eks/config"
)

const servicesConfig = `name: shop
rds:
  - endpoint: orders-db.abc123.us-east-1.rds.amazonaws.com
    engine: postgres
    version: "17"
    dbName: orders
    masterUsername: app
    masterPassword: ${PG_PASSWORD}
s3:
  buckets: [my-bucket]
podIdentity:
  - namespace: shop
    serviceAccount: app
    roleArn: arn:aws:iam::000000000000:role/app
    s3: { read: [my-bucket], write: [my-bucket] }
`

var owner = cluster.Settings{Owner: "eks-test", Env: []string{"PG_PASSWORD=wrong", "PG_PASSWORD=hunter22"}}

func openEKS(t *testing.T, o *AddonOptions) *eksAddon {
	t.Helper()
	a, err := Driver("localcloud-aws-eks:dev").Open(t.Context(), o, owner)
	if err != nil {
		t.Fatal(err)
	}
	return a.(*eksAddon) //nolint:forcetypeassert // the driver's own type
}

// The add-on's outputs are exactly the services add-on's for the same file
// and namespace, which TestServicesAddonOutputsAreStable pins.
func TestEKSAddonOutputsAreTheServicesAddons(t *testing.T) {
	t.Parallel()
	a := openEKS(t, &AddonOptions{Config: servicesConfig, Namespace: "shop"})
	got, err := a.Outputs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f, err := config.ParseServices([]byte(servicesConfig), lookupIn(owner.Env))
	if err != nil {
		t.Fatal(err)
	}
	ref, ok := Services(ServicesOptions{File: f, Namespace: "shop"}).(addon.Outputter)
	if !ok {
		t.Fatal("the services add-on is no Outputter")
	}
	want, err := ref.Outputs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, wantJSON := mustJSON(t, got), mustJSON(t, want)
	if gotJSON != wantJSON {
		t.Errorf("outputs\n%s\nwant the services add-on's\n%s", gotJSON, wantJSON)
	}
	rds := got.Services["rds/orders-db"]
	if got.Values["KIND_AWS_S3_MY_BUCKET_NAME"] != "my-bucket" ||
		rds.Capabilities["postgres"].Secrets[0] != "password" || rds.Secrets["password"].Namespace != "shop" {
		t.Errorf("outputs %s", gotJSON)
	}
	// The data services are the instance's, not the cluster's own.
	c := a.cluster.(*clusterAddon) //nolint:forcetypeassert // Cluster's type
	if c.opts.File.HasServices() || len(c.opts.File.PodIdentity) > 0 || c.opts.File.Name != "shop" {
		t.Errorf("the cluster's file keeps data services or loses its name: %+v", c.opts.File)
	}
	if s := a.services.(*services); s.opts.File.RDS[0].MasterPassword != "hunter22" { //nolint:forcetypeassert // Services' type
		t.Errorf("the password expanded from the settings' environment to %q", s.opts.File.RDS[0].MasterPassword)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// With no config the add-on makes a cluster of every default, named
// kind-aws, and offers nothing.
func TestEKSAddonDefaults(t *testing.T) {
	t.Parallel()
	a := openEKS(t, &AddonOptions{})
	c := a.cluster.(*clusterAddon) //nolint:forcetypeassert // Cluster's type
	if a.services != nil || c.opts.File.Name != "kind-aws" || c.opts.Image != "localcloud-aws-eks:dev" {
		t.Errorf("defaults: services %v, name %q, image %q", a.services, c.opts.File.Name, c.opts.Image)
	}
	out, err := a.Outputs(t.Context())
	if err != nil || out.Prefix != OutputPrefix || len(out.Values)+len(out.Services) != 0 {
		t.Errorf("outputs %+v, %v; want none", out, err)
	}
	if a.Name() != "eks" || Driver("x").Name() != "eks" {
		t.Errorf("name %q", a.Name())
	}
}

func TestEKSAddonRefusals(t *testing.T) {
	t.Parallel()
	d := Driver("img")
	if _, err := d.Open(t.Context(), &AddonOptions{}, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v", err)
	}
	var oe *cluster.OptionsError
	if _, err := d.Open(t.Context(), &AddonOptions{Namespace: "kind-aws"}, owner); !errors.As(err, &oe) {
		t.Errorf("namespace kind-aws: %v", err)
	}
	if _, err := d.Open(t.Context(), &AddonOptions{Config: "nope: [1"}, owner); !errors.As(err, &oe) {
		t.Errorf("config that is no YAML: %v", err)
	}
	if _, err := d.Open(t.Context(), &AddonOptions{Config: "unknownKey: 1\n"}, owner); !errors.As(err, &oe) {
		t.Errorf("config with an unknown key: %v", err)
	}
	if _, err := Driver("").Open(t.Context(), &AddonOptions{}, owner); !errors.As(err, &oe) {
		t.Errorf("no image: %v", err)
	}
	// A docker session is refused before anything.
	a := openEKS(t, &AddonOptions{})
	var unsupported *cluster.UnsupportedError
	if _, err := a.Install(t.Context(), dockerSession{}); !errors.As(err, &unsupported) {
		t.Errorf("Install on docker: %v", err)
	}
	if err := a.Uninstall(t.Context(), dockerSession{}); !errors.As(err, &unsupported) {
		t.Errorf("Uninstall on docker: %v", err)
	}
}

// dockerSession is a session of a Docker daemon.
type dockerSession struct{ capsSession }

func (dockerSession) Kind() engine.SessionKind { return engine.SessionDocker }
