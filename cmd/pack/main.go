// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command pack is the AWS cloud pack, as the registry plugin
// cloud/aws/pack that localcloud launches. Run by hand it says so and exits.
package main

import (
	"fmt"
	"os"

	"github.com/localcloud-io/localcloud/pack"

	"github.com/localcloud-io/localcloud-aws/awspack"
)

// Version is set at build time.
var Version = "dev"

func main() {
	if !pack.Launched(awspack.Cloud) {
		fmt.Fprintf(
			os.Stderr,
			"this is the AWS pack %s, a localcloud plugin: run it with `localcloud start` (or `localaws start`)\n",
			Version,
		) //nolint:errcheck // nowhere else to say it
		os.Exit(2)
	}
	pack.Serve(awspack.Cloud, awspack.New(Version))
}
