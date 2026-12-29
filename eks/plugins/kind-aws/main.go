// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command kind-aws is the kind-aws provider as a cluster-providers plugin,
// published at localcloud-io/cluster/provider/kind-aws, so a backends file's
// `provider: kind-aws` makes a kind cluster from a kind-aws.yml with the
// eks cluster add-ons (package provider's driver, served with
// plugin/serve). A host launches it; run by hand, it says so and exits.
package main

import (
	"github.com/blairham/cluster-providers/plugin/serve"

	"github.com/localcloud-io/localcloud-aws/eks/internal/lifecycle"
	"github.com/localcloud-io/localcloud-aws/eks/provider"
)

// Version is set at build time to the release, vX.Y.Z: it picks the eks
// image, ghcr.io/localcloud-io/localcloud-aws-eks:X.Y.Z. A development build
// uses localcloud-aws-eks:dev.
var Version = "dev"

func main() { serve.Provider(provider.DriverWithImage(lifecycle.DefaultImage(Version))) }
