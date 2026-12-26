// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/blairham/localaws/internal/gateway"
	"github.com/blairham/localaws/internal/lambda"
)

// gatewayOptions is how the gateway is built for c: the Lambda executor.
// A kube executor's configuration is read now, so a pod that lacks it
// fails at start rather than at a function's first invoke.
func (c *serveConfig) gatewayOptions() ([]gateway.Option, error) {
	switch c.lambdaExecutor {
	case "", "process":
		return nil, nil
	case "kube":
		kc, err := lambda.KubeConfigFromEnv()
		if err != nil {
			return nil, err
		}
		return []gateway.Option{gateway.WithLambdaExecutor(func() lambda.Executor {
			return lambda.NewKubeExecutor(kc)
		})}, nil
	}
	return nil, fmt.Errorf("unknown Lambda executor %q: process or kube", c.lambdaExecutor)
}

// runFetchCode is a function pod's init container: it fetches the
// function's package from localaws and unpacks it. Not for people.
func runFetchCode(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: localaws lambda-fetch-code <url> <dir>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return lambda.FetchCode(ctx, args[0], args[1])
}
