// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

// goBootstrap is a provided-runtime function: a Runtime API client in Go
// that echoes the event with the OS it ran on.
const goBootstrap = `package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
)

func main() {
	api := "http://" + os.Getenv("AWS_LAMBDA_RUNTIME_API") + "/2018-06-01/runtime/invocation/"
	for {
		resp, err := http.Get(api + "next")
		if err != nil {
			os.Exit(1)
		}
		event, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		id := resp.Header.Get("Lambda-Runtime-Aws-Request-Id")
		fmt.Println("go bootstrap on", runtime.GOOS)
		out := fmt.Sprintf("{\"os\":%q,\"event\":%s}", runtime.GOOS, event)
		r, err := http.Post(api+id+"/response", "application/json", bytes.NewBufferString(out))
		if err == nil {
			r.Body.Close()
		}
	}
}
`

// TestLambdaKindE2E runs functions as pods in a real kind cluster. It
// runs only against a localaws started by the kind runtime:
//
//	localaws start -cluster localaws-e2e -listen :4600 -services lambda
//	LOCALAWS_E2E_ENDPOINT=http://127.0.0.1:4600 go test ./internal/gateway -run TestLambdaKindE2E -v
func TestLambdaKindE2E(t *testing.T) {
	endpoint := os.Getenv("LOCALAWS_E2E_ENDPOINT")
	if endpoint == "" {
		t.Skip("LOCALAWS_E2E_ENDPOINT is not set; this test needs a localaws in a kind cluster")
	}
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
		config.WithBaseEndpoint(endpoint),
	)
	if err != nil {
		t.Fatal(err)
	}
	c := lambda.NewFromConfig(cfg)

	// A Linux bootstrap, built here whatever this machine runs.
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "main.go"), []byte(goBootstrap), 0o600); err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(ctx, "go", "build", "-o", "bootstrap", "main.go")
	build.Dir = dir
	build.Env = append(
		os.Environ(),
		"GOOS=linux",
		"GOARCH="+runtime.GOARCH,
		"CGO_ENABLED=0",
		"GOFLAGS=",
		"GO111MODULE=off",
	)
	if out, berr := build.CombinedOutput(); berr != nil {
		t.Fatalf("building the bootstrap: %v\n%s", berr, out)
	}
	boot, err := os.ReadFile(filepath.Join(dir, "bootstrap"))
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, handler string
		runtime       lambdatypes.Runtime
		files         map[string]string
		want, log     string
	}{
		{
			"e2e-node", "index.handler", lambdatypes.RuntimeNodejs22x,
			map[string]string{"index.mjs": `export const handler = async (event) => {
  console.log("node in a pod");
  const r = await fetch(process.env.AWS_ENDPOINT_URL + "/_localaws/health");
  return { echo: event, localaws: r.status, root: process.env.LAMBDA_TASK_ROOT };
};`},
			`"localaws":200`, "node in a pod",
		},
		{
			"e2e-python",
			"app.handler",
			lambdatypes.RuntimePython313,
			map[string]string{
				"app.py": "import sys\n\ndef handler(event, context):\n    print('python in a pod')\n    return {'echo': event, 'version': sys.version_info[1], 'fn': context.function_name}\n",
			},
			`"fn": "e2e-python"`,
			"python in a pod",
		},
		{
			"e2e-provided", "unused", lambdatypes.RuntimeProvidedal2023,
			map[string]string{"bootstrap": string(boot)},
			`"os":"linux"`, "go bootstrap on linux",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _ = c.DeleteFunction(ctx, &lambda.DeleteFunctionInput{FunctionName: aws.String(tc.name)})
			if _, err := c.CreateFunction(ctx, &lambda.CreateFunctionInput{
				FunctionName: aws.String(tc.name), Runtime: tc.runtime, Handler: aws.String(tc.handler),
				Role: aws.String(testRole), Code: &lambdatypes.FunctionCode{ZipFile: zipOf(t, tc.files)}, Timeout: aws.Int32(30),
			}); err != nil {
				t.Fatal(err)
			}
			// Pending while the node pulls the runtime's base image.
			start := time.Now()
			if err := lambda.NewFunctionActiveV2Waiter(c).
				Wait(ctx, &lambda.GetFunctionInput{FunctionName: aws.String(tc.name)}, 15*time.Minute); err != nil {
				t.Fatalf("waiting for Active: %v", err)
			}
			t.Logf("Active after %s", time.Since(start).Round(time.Millisecond))
			t.Cleanup(func() {
				_, _ = c.DeleteFunction(context.Background(), &lambda.DeleteFunctionInput{FunctionName: aws.String(tc.name)})
			})
			for i := range 2 { // cold (the pod starts, the image may be pulled), then warm
				start := time.Now()
				out := invoke(t, c, tc.name, `{"n":1}`)
				logs, _ := base64.StdEncoding.DecodeString(aws.ToString(out.LogResult))
				t.Logf("invoke %d took %s: %s", i, time.Since(start).Round(time.Millisecond), out.Payload)
				if out.FunctionError != nil || !strings.Contains(string(out.Payload), tc.want) {
					t.Fatalf(
						"invoke %d: FunctionError %q, payload %s\nlogs:\n%s",
						i,
						aws.ToString(out.FunctionError),
						out.Payload,
						logs,
					)
				}
				if !strings.Contains(string(logs), tc.log) {
					t.Errorf("invoke %d log tail lacks %q:\n%s", i, tc.log, logs)
				}
				var echo struct{ Echo map[string]int }
				if json.Unmarshal(out.Payload, &echo) == nil && echo.Echo != nil && echo.Echo["n"] != 1 {
					t.Errorf("invoke %d echoed %s", i, out.Payload)
				}
			}
		})
	}
}
