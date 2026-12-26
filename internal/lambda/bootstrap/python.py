# SPDX-FileCopyrightText: 2026 Blair Hamilton
# SPDX-License-Identifier: Apache-2.0

"""localaws's Python runtime client: polls the Lambda Runtime API and
calls the function's handler, as the python runtimes' client does."""

import importlib
import json
import logging
import os
import sys
import time
import traceback
import urllib.request

API = "http://%s/2018-06-01/runtime" % os.environ["AWS_LAMBDA_RUNTIME_API"]
ROOT = os.environ["LAMBDA_TASK_ROOT"]


class Context:
    def __init__(self, headers):
        self.aws_request_id = headers.get("Lambda-Runtime-Aws-Request-Id")
        self.invoked_function_arn = headers.get("Lambda-Runtime-Invoked-Function-Arn")
        self.function_name = os.environ.get("AWS_LAMBDA_FUNCTION_NAME")
        self.function_version = os.environ.get("AWS_LAMBDA_FUNCTION_VERSION")
        self.memory_limit_in_mb = os.environ.get("AWS_LAMBDA_FUNCTION_MEMORY_SIZE")
        self.log_group_name = os.environ.get("AWS_LAMBDA_LOG_GROUP_NAME")
        self.log_stream_name = os.environ.get("AWS_LAMBDA_LOG_STREAM_NAME")
        self._deadline = int(headers.get("Lambda-Runtime-Deadline-Ms", "0"))
        cc = headers.get("Lambda-Runtime-Client-Context")
        self.client_context = json.loads(cc) if cc else None
        self.identity = None

    def get_remaining_time_in_millis(self):
        return max(0, self._deadline - int(time.time() * 1000))


def post(url, body, error_type=None):
    req = urllib.request.Request(url, data=body.encode(), method="POST")
    req.add_header("Content-Type", "application/json")
    if error_type:
        req.add_header("Lambda-Runtime-Function-Error-Type", error_type)
    urllib.request.urlopen(req).read()


def error_of(err, kind=None):
    return {
        "errorMessage": str(err),
        "errorType": kind or type(err).__name__,
        "requestId": "",
        "stackTrace": traceback.format_list(traceback.extract_tb(err.__traceback__)),
    }


class RequestIdFilter(logging.Filter):
    request_id = None

    def filter(self, record):
        record.aws_request_id = RequestIdFilter.request_id
        return True


def setup_logging():
    handler = logging.StreamHandler(sys.stdout)
    handler.setFormatter(logging.Formatter(
        "[%(levelname)s]\t%(asctime)s.%(msecs)03dZ\t%(aws_request_id)s\t%(message)s\n",
        "%Y-%m-%dT%H:%M:%S"))
    handler.addFilter(RequestIdFilter())
    logging.Formatter.converter = time.gmtime
    root = logging.getLogger()
    root.addHandler(handler)
    root.setLevel(logging.WARNING)


def load():
    handler = os.environ.get("_HANDLER", "")
    module_name, _, func = handler.rpartition(".")
    if not module_name or not func:
        raise LambdaError("Runtime.MalformedHandlerName", "Bad handler '%s': not enough values to unpack" % handler)
    sys.path.insert(0, ROOT)
    try:
        module = importlib.import_module(module_name.replace("/", "."))
    except ImportError as err:
        raise LambdaError("Runtime.ImportModuleError", "Unable to import module '%s': %s" % (module_name, err)) from err
    except SyntaxError as err:
        raise LambdaError("Runtime.UserCodeSyntaxError", "Syntax error in module '%s': %s" % (module_name, err)) from err
    fn = getattr(module, func, None)
    if fn is None:
        raise LambdaError("Runtime.HandlerNotFound", "Handler '%s' missing on module '%s'" % (func, module_name))
    return fn


class LambdaError(Exception):
    def __init__(self, kind, message):
        super().__init__(message)
        self.kind = kind


def main():
    setup_logging()
    try:
        fn = load()
    except Exception as err:  # noqa: BLE001 - any init failure is reported
        e = error_of(err, getattr(err, "kind", None))
        print("[ERROR] %s: %s" % (e["errorType"], e["errorMessage"]), flush=True)
        post(API + "/init/error", json.dumps(e), e["errorType"])
        sys.exit(1)
    while True:
        try:
            res = urllib.request.urlopen(API + "/invocation/next")
        except Exception:  # noqa: BLE001 - localaws stopped the environment
            sys.exit(0)
        event = json.loads(res.read() or b"null")
        ctx = Context(res.headers)
        RequestIdFilter.request_id = ctx.aws_request_id
        os.environ["_X_AMZN_TRACE_ID"] = res.headers.get("Lambda-Runtime-Trace-Id", "")
        try:
            result = fn(event, ctx)
            body = json.dumps(result)
        except Exception as err:  # noqa: BLE001 - a handler failure is the invocation's error
            e = error_of(err)
            e["requestId"] = ctx.aws_request_id
            print("[ERROR] %s: %s\nTraceback (most recent call last):\n%s" % (
                e["errorType"], e["errorMessage"], "".join(e["stackTrace"])), flush=True)
            post("%s/invocation/%s/error" % (API, ctx.aws_request_id), json.dumps(e), e["errorType"])
            continue
        post("%s/invocation/%s/response" % (API, ctx.aws_request_id), body)


main()
