// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command localaws is the localaws add-on as a cluster-providers plugin,
// published at localcloud-io/cluster/addon/localaws: awspack's add-on
// driver (the gateway in a cluster), served with plugin/serve. A host
// launches it; run by hand, it says so and exits.
package main

import (
	"github.com/blairham/cluster-providers/plugin/serve"

	"github.com/localcloud-io/localcloud-aws/awspack"
)

// Version is set at build time; it picks the default gateway image.
var Version = "dev"

func main() { serve.Addon(awspack.AddonDriver(Version)) }
