// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command eks is the eks add-on as a cluster-providers plugin, published at
// localcloud-io/cluster/addon/eks: what kind-aws adds to a cluster (the
// cluster add-ons and the data services, package eks's Driver), served with
// plugin/serve. A host launches it; run by hand, it says so and exits.
package main

import (
	"github.com/blairham/cluster-providers/plugin/serve"

	"github.com/localcloud-io/localcloud-aws/eks"
	"github.com/localcloud-io/localcloud-aws/eks/internal/lifecycle"
)

// Version is set at build time to the release, vX.Y.Z: it picks the eks
// image, ghcr.io/localcloud-io/localcloud-aws-eks:X.Y.Z. A development build
// uses localcloud-aws-eks:dev.
var Version = "dev"

func main() { serve.Addon(eks.Driver(lifecycle.DefaultImage(Version))) }
