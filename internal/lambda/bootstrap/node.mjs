// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// localaws's Node.js runtime client: polls the Lambda Runtime API and
// calls the function's handler, as the nodejs runtimes' client does.
import { existsSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { format } from "node:util";
import { pathToFileURL } from "node:url";

const api = `http://${process.env.AWS_LAMBDA_RUNTIME_API}/2018-06-01/runtime`;
const root = process.env.LAMBDA_TASK_ROOT;
let requestId;

// Lambda's log line format: time, request ID, level, message.
for (const [method, level] of [["log", "INFO"], ["info", "INFO"], ["warn", "WARN"], ["error", "ERROR"], ["debug", "DEBUG"], ["trace", "TRACE"]]) {
  console[method] = (...args) => {
    process.stdout.write(`${new Date().toISOString()}\t${requestId ?? "undefined"}\t${level}\t${format(...args).replaceAll("\n", "\r")}\n`);
  };
}

function errorOf(err) {
  if (err instanceof Error) {
    return { errorType: err.name, errorMessage: err.message, trace: (err.stack ?? "").split("\n") };
  }
  return { errorType: "Error", errorMessage: typeof err === "string" ? err : JSON.stringify(err), trace: [] };
}

async function post(url, body, errorType) {
  const headers = { "Content-Type": "application/json" };
  if (errorType) headers["Lambda-Runtime-Function-Error-Type"] = errorType;
  await fetch(url, { method: "POST", headers, body });
}

async function load() {
  const handler = process.env._HANDLER ?? "";
  const dot = handler.lastIndexOf(".");
  if (dot < 1) {
    throw Object.assign(new Error(`Bad handler ${handler}: it must be file.function`), { name: "Runtime.MalformedHandlerName" });
  }
  const base = path.resolve(root, handler.slice(0, dot));
  const name = handler.slice(dot + 1);
  let mod;
  const file = [".mjs", ".js", ".cjs"].map((ext) => base + ext).find(existsSync);
  if (!file) {
    throw Object.assign(new Error(`Cannot find module '${path.relative(root, base)}'`), { name: "Runtime.ImportModuleError" });
  }
  if (file.endsWith(".cjs")) {
    mod = createRequire(file)(file);
  } else {
    mod = await import(pathToFileURL(file).href);
  }
  const fn = mod[name] ?? mod.default?.[name];
  if (typeof fn !== "function") {
    throw Object.assign(new Error(`${path.relative(root, file)}.${name} is undefined or not exported`), { name: "Runtime.HandlerNotFound" });
  }
  return fn;
}

function invoke(fn, event, context) {
  return new Promise((resolve, reject) => {
    const callback = (err, result) => (err ? reject(err) : resolve(result));
    try {
      const out = fn(event, context, callback);
      if (out && typeof out.then === "function") out.then(resolve, reject);
      else if (fn.length < 3) resolve(out);
    } catch (err) {
      reject(err);
    }
  });
}

let fn;
try {
  fn = await load();
} catch (err) {
  console.error(JSON.stringify(errorOf(err)));
  await post(`${api}/init/error`, JSON.stringify(errorOf(err)), err.name);
  process.exit(1);
}

for (;;) {
  const res = await fetch(`${api}/invocation/next`);
  if (!res.ok) process.exit(0);
  const event = await res.json();
  requestId = res.headers.get("lambda-runtime-aws-request-id");
  const deadline = Number(res.headers.get("lambda-runtime-deadline-ms"));
  const cc = res.headers.get("lambda-runtime-client-context");
  const context = {
    awsRequestId: requestId,
    invokedFunctionArn: res.headers.get("lambda-runtime-invoked-function-arn"),
    functionName: process.env.AWS_LAMBDA_FUNCTION_NAME,
    functionVersion: process.env.AWS_LAMBDA_FUNCTION_VERSION,
    memoryLimitInMB: process.env.AWS_LAMBDA_FUNCTION_MEMORY_SIZE,
    logGroupName: process.env.AWS_LAMBDA_LOG_GROUP_NAME,
    logStreamName: process.env.AWS_LAMBDA_LOG_STREAM_NAME,
    clientContext: cc ? JSON.parse(cc) : undefined,
    callbackWaitsForEmptyEventLoop: true,
    getRemainingTimeInMillis: () => Math.max(0, deadline - Date.now()),
  };
  process.env._X_AMZN_TRACE_ID = res.headers.get("lambda-runtime-trace-id") ?? "";
  try {
    const result = await invoke(fn, event, context);
    await post(`${api}/invocation/${requestId}/response`, JSON.stringify(result ?? null));
  } catch (err) {
    const e = errorOf(err);
    console.error(`Invoke Error \t${JSON.stringify(e)}`);
    await post(`${api}/invocation/${requestId}/error`, JSON.stringify(e), e.errorType);
  }
}
