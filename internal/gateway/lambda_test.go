// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

const testRole = "arn:aws:iam::000000000000:role/lambda-test"

// zipOf packages files (name to content) as a function's zip.
func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func needs(t *testing.T, bin string) {
	t.Helper()
	if _, err := exec.LookPath(bin); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not installed; CI must run the Lambda tests, not skip them", bin)
		}
		t.Skipf("%s is not installed; the process executor runs functions with it", bin)
	}
}

func createFunction(t *testing.T, c *lambda.Client, in *lambda.CreateFunctionInput) {
	t.Helper()
	if in.Role == nil {
		in.Role = aws.String(testRole)
	}
	if _, err := c.CreateFunction(ctx, in); err != nil {
		t.Fatalf("CreateFunction %s: %v", aws.ToString(in.FunctionName), err)
	}
	w := lambda.NewFunctionActiveV2Waiter(c)
	if err := w.Wait(ctx, &lambda.GetFunctionInput{FunctionName: in.FunctionName}, 10*time.Second); err != nil {
		t.Fatalf("FunctionActiveV2 waiter: %v", err)
	}
}

func invoke(t *testing.T, c *lambda.Client, name, payload string) *lambda.InvokeOutput {
	t.Helper()
	out, err := c.Invoke(ctx, &lambda.InvokeInput{
		FunctionName: aws.String(name), Payload: []byte(payload), LogType: lambdatypes.LogTypeTail,
	})
	if err != nil {
		t.Fatalf("Invoke %s: %v", name, err)
	}
	return out
}

const nodeHandler = `
export const handler = async (event, context) => {
  console.log("hello from", context.functionName);
  const health = await fetch(process.env.AWS_ENDPOINT_URL + "/_localaws/health");
  return {
    echo: event,
    greeting: process.env.GREETING,
    region: process.env.AWS_REGION,
    requestId: context.awsRequestId,
    arn: context.invokedFunctionArn,
    remaining: context.getRemainingTimeInMillis() > 0,
    localaws: health.status,
  };
};
`

func TestLambdaNode(t *testing.T) {
	needs(t, "node")
	cfg, _ := setup(t)
	c := lambda.NewFromConfig(cfg)
	createFunction(t, c, &lambda.CreateFunctionInput{
		FunctionName: aws.String("greeter"), Runtime: lambdatypes.RuntimeNodejs22x, Handler: aws.String("index.handler"),
		Code:        &lambdatypes.FunctionCode{ZipFile: zipOf(t, map[string]string{"index.mjs": nodeHandler})},
		Environment: &lambdatypes.Environment{Variables: map[string]string{"GREETING": "hi"}},
		Description: aws.String("says hello"), Timeout: aws.Int32(5),
	})

	out := invoke(t, c, "greeter", `{"n":1}`)
	if out.StatusCode != 200 || out.FunctionError != nil {
		t.Fatalf(
			"Invoke status %d, FunctionError %v, payload %s",
			out.StatusCode,
			aws.ToString(out.FunctionError),
			out.Payload,
		)
	}
	var got struct {
		Echo                        map[string]int
		Greeting, Region, RequestID string
		Arn                         string
		Remaining                   bool
		Localaws                    int
	}
	if err := json.Unmarshal(out.Payload, &got); err != nil {
		t.Fatalf("payload %s: %v", out.Payload, err)
	}
	if got.Echo["n"] != 1 || got.Greeting != "hi" || got.Region != "us-east-1" || got.RequestID == "" ||
		got.Arn != "arn:aws:lambda:us-east-1:000000000000:function:greeter" || !got.Remaining || got.Localaws != 200 {
		t.Errorf("payload = %s", out.Payload)
	}
	logs, err := base64.StdEncoding.DecodeString(aws.ToString(out.LogResult))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"START RequestId: ", "\tINFO\thello from greeter", "END RequestId: ", "REPORT RequestId: "} {
		if !strings.Contains(string(logs), want) {
			t.Errorf("log tail lacks %q:\n%s", want, logs)
		}
	}

	// Warm reuse: a second invoke runs in the same environment, and
	// concurrent ones in more.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if o := invoke(t, c, "greeter", `{"n":2}`); o.FunctionError != nil {
				t.Errorf("concurrent invoke: %s", o.Payload)
			}
		})
	}
	wg.Wait()

	// Event and DryRun.
	ev, err := c.Invoke(
		ctx,
		&lambda.InvokeInput{FunctionName: aws.String("greeter"), InvocationType: lambdatypes.InvocationTypeEvent},
	)
	if err != nil || ev.StatusCode != 202 {
		t.Errorf("Event invoke: %v, status %d", err, ev.StatusCode)
	}
	dry, err := c.Invoke(
		ctx,
		&lambda.InvokeInput{FunctionName: aws.String("greeter"), InvocationType: lambdatypes.InvocationTypeDryRun},
	)
	if err != nil || dry.StatusCode != 204 {
		t.Errorf("DryRun invoke: %v, status %d", err, dry.StatusCode)
	}

	// New code and configuration take effect on the next invoke.
	if _, err = c.UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{
		FunctionName: aws.String("greeter"),
		ZipFile: zipOf(
			t,
			map[string]string{"index.js": `exports.handler = (e, c, cb) => cb(null, "v2 " + process.env.GREETING);`},
		),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = c.UpdateFunctionConfiguration(ctx, &lambda.UpdateFunctionConfigurationInput{
		FunctionName: aws.String("greeter"),
		Environment:  &lambdatypes.Environment{Variables: map[string]string{"GREETING": "hello"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err = lambda.NewFunctionUpdatedV2Waiter(c).
		Wait(ctx, &lambda.GetFunctionInput{FunctionName: aws.String("greeter")}, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if o := invoke(t, c, "greeter", `{}`); string(o.Payload) != `"v2 hello"` {
		t.Errorf("after update, payload = %s", o.Payload)
	}

	got2, err := c.GetFunction(
		ctx,
		&lambda.GetFunctionInput{FunctionName: aws.String("arn:aws:lambda:us-east-1:000000000000:function:greeter")},
	)
	if err != nil {
		t.Fatal(err)
	}
	conf := got2.Configuration
	if aws.ToString(conf.Description) != "says hello" || aws.ToInt32(conf.Timeout) != 5 ||
		conf.State != lambdatypes.StateActive ||
		conf.Environment.Variables["GREETING"] != "hello" ||
		aws.ToString(conf.CodeSha256) == "" {
		t.Errorf("GetFunction configuration = %+v", conf)
	}
	list, err := c.ListFunctions(ctx, &lambda.ListFunctionsInput{})
	if err != nil || len(list.Functions) != 1 || aws.ToString(list.Functions[0].FunctionName) != "greeter" {
		t.Errorf("ListFunctions = %+v, %v", list, err)
	}
	if _, err = c.DeleteFunction(ctx, &lambda.DeleteFunctionInput{FunctionName: aws.String("greeter")}); err != nil {
		t.Fatal(err)
	}
	_, err = c.Invoke(ctx, &lambda.InvokeInput{FunctionName: aws.String("greeter")})
	var nf *lambdatypes.ResourceNotFoundException
	if !errors.As(err, &nf) {
		t.Errorf("Invoke after delete: %v, want ResourceNotFoundException", err)
	}
}

const pythonHandler = `
import os, time

def handler(event, context):
    print("got", event)
    if event.get("fail"):
        raise ValueError("bad input")
    if event.get("sleep"):
        time.sleep(event["sleep"])
    return {"pid": os.getpid(), "fn": context.function_name}
`

func TestLambdaPython(t *testing.T) {
	needs(t, "python3")
	cfg, _ := setup(t)
	c := lambda.NewFromConfig(cfg)
	createFunction(t, c, &lambda.CreateFunctionInput{
		FunctionName: aws.String("py"), Runtime: lambdatypes.RuntimePython313, Handler: aws.String("app.handler"),
		Code:    &lambdatypes.FunctionCode{ZipFile: zipOf(t, map[string]string{"app.py": pythonHandler})},
		Timeout: aws.Int32(1),
	})

	out := invoke(t, c, "py", `{"x":1}`)
	var ok struct {
		Fn  string
		Pid int
	}
	if err := json.Unmarshal(out.Payload, &ok); err != nil || out.FunctionError != nil || ok.Fn != "py" {
		t.Fatalf("Invoke = %s (%v)", out.Payload, aws.ToString(out.FunctionError))
	}
	if logs, _ := base64.StdEncoding.DecodeString(
		aws.ToString(out.LogResult),
	); !strings.Contains(
		string(logs),
		"got {'x': 1}",
	) {
		t.Errorf("log tail lacks the print:\n%s", logs)
	}
	if again := invoke(t, c, "py", `{}`); !strings.Contains(string(again.Payload), `"pid": `+jsonInt(ok.Pid)) {
		t.Errorf("second invoke ran in a new environment: %s, first pid %d", again.Payload, ok.Pid)
	}

	fail := invoke(t, c, "py", `{"fail":true}`)
	if aws.ToString(fail.FunctionError) != "Unhandled" || fail.StatusCode != 200 {
		t.Errorf("failing invoke: FunctionError %q, status %d", aws.ToString(fail.FunctionError), fail.StatusCode)
	}
	var e struct{ ErrorType, ErrorMessage string }
	if err := json.Unmarshal(
		fail.Payload,
		&e,
	); err != nil || e.ErrorType != "ValueError" ||
		e.ErrorMessage != "bad input" {
		t.Errorf("error payload = %s", fail.Payload)
	}

	slow := invoke(t, c, "py", `{"sleep":5}`)
	if aws.ToString(slow.FunctionError) != "Unhandled" ||
		!strings.Contains(string(slow.Payload), "Task timed out after 1.00 seconds") {
		t.Errorf("timed-out invoke: FunctionError %q, payload %s", aws.ToString(slow.FunctionError), slow.Payload)
	}
	// The environment that timed out is gone; the next invoke starts a new one.
	if after := invoke(t, c, "py", `{}`); after.FunctionError != nil {
		t.Errorf("invoke after a timeout: %s", after.Payload)
	}
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestLambdaErrors(t *testing.T) {
	cfg, _ := setup(t)
	c := lambda.NewFromConfig(cfg)
	code := &lambdatypes.FunctionCode{ZipFile: zipOf(t, map[string]string{"app.py": pythonHandler})}

	_, err := c.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: aws.String("missing")})
	var nf *lambdatypes.ResourceNotFoundException
	if !errors.As(err, &nf) {
		t.Errorf("GetFunction missing: %v, want ResourceNotFoundException", err)
	}
	_, err = c.CreateFunction(ctx, &lambda.CreateFunctionInput{
		FunctionName: aws.String("old"), Runtime: lambdatypes.RuntimePython27, Handler: aws.String("app.handler"),
		Role: aws.String(testRole), Code: code,
	})
	var inv *lambdatypes.InvalidParameterValueException
	if !errors.As(err, &inv) {
		t.Errorf("CreateFunction python2.7: %v, want InvalidParameterValueException", err)
	}
	_, err = c.CreateFunction(ctx, &lambda.CreateFunctionInput{
		FunctionName: aws.String("nozip"), Runtime: lambdatypes.RuntimePython313, Handler: aws.String("app.handler"),
		Role: aws.String(testRole), Code: &lambdatypes.FunctionCode{ZipFile: []byte("not a zip")},
	})
	if !errors.As(err, &inv) {
		t.Errorf("CreateFunction with a bad zip: %v, want InvalidParameterValueException", err)
	}
	in := &lambda.CreateFunctionInput{
		FunctionName: aws.String("twice"), Runtime: lambdatypes.RuntimePython313, Handler: aws.String("app.handler"),
		Role: aws.String(testRole), Code: code,
	}
	if _, err = c.CreateFunction(ctx, in); err != nil {
		t.Fatal(err)
	}
	_, err = c.CreateFunction(ctx, in)
	var conflict *lambdatypes.ResourceConflictException
	if !errors.As(err, &conflict) {
		t.Errorf("CreateFunction twice: %v, want ResourceConflictException", err)
	}

	// A provided runtime without a bootstrap fails at invoke, as Lambda does.
	createFunction(t, c, &lambda.CreateFunctionInput{
		FunctionName: aws.String("noboot"), Runtime: lambdatypes.RuntimeProvidedal2023, Handler: aws.String("x"),
		Code: &lambdatypes.FunctionCode{ZipFile: zipOf(t, map[string]string{"main.go": "package main"})},
	})
	out := invoke(t, c, "noboot", `{}`)
	if aws.ToString(out.FunctionError) != "Unhandled" ||
		!strings.Contains(string(out.Payload), "Runtime.InvalidEntrypoint") {
		t.Errorf("invoke without a bootstrap: FunctionError %q, payload %s", aws.ToString(out.FunctionError), out.Payload)
	}
}

func TestLambdaInitError(t *testing.T) {
	needs(t, "node")
	cfg, _ := setup(t)
	c := lambda.NewFromConfig(cfg)
	createFunction(t, c, &lambda.CreateFunctionInput{
		FunctionName: aws.String("broken"), Runtime: lambdatypes.RuntimeNodejs22x, Handler: aws.String("index.nope"),
		Code: &lambdatypes.FunctionCode{ZipFile: zipOf(t, map[string]string{"index.mjs": "export const handler = () => 1;"})},
	})
	out := invoke(t, c, "broken", `{}`)
	if aws.ToString(out.FunctionError) != "Unhandled" ||
		!strings.Contains(string(out.Payload), "Runtime.HandlerNotFound") {
		t.Errorf("invoke with a missing handler: FunctionError %q, payload %s", aws.ToString(out.FunctionError), out.Payload)
	}
}

// TestLambdaDisableStopsRuntimes checks that disabling Lambda stops the
// function processes it started, as heavy services must.
func TestLambdaDisableStopsRuntimes(t *testing.T) {
	needs(t, "python3")
	gw := gateway.New([]string{"lambda"}, "test", slog.New(slog.DiscardHandler))
	cfg, _ := setupGateway(t, gw)
	c := lambda.NewFromConfig(cfg)
	createFunction(t, c, &lambda.CreateFunctionInput{
		FunctionName: aws.String("py"), Runtime: lambdatypes.RuntimePython313, Handler: aws.String("app.handler"),
		Code: &lambdatypes.FunctionCode{ZipFile: zipOf(t, map[string]string{"app.py": pythonHandler})},
	})
	var got struct{ Pid int }
	if err := json.Unmarshal(invoke(t, c, "py", `{}`).Payload, &got); err != nil || got.Pid == 0 {
		t.Fatalf("no pid from the function: %v", err)
	}
	if !processAlive(got.Pid) {
		t.Fatalf("the warm environment (pid %d) is not running after the invoke", got.Pid)
	}
	if err := gw.Disable("lambda"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(got.Pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d still runs after Lambda was disabled", got.Pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
