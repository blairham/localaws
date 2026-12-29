#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Blair Hamilton
# SPDX-License-Identifier: Apache-2.0
#
# The S3 parity suite against a real target: CI's "S3 parity" job.
#
#   internal/s3/parity/run.sh gateway     the gateway built from this tree, a
#                                         binary on -data-dir with -auth sigv4
#   internal/s3/parity/run.sh seaweedfs   the oracle: SeaweedFS at the image
#                                         kind-aws pins, configured as kind-aws
#                                         configures it (needs docker)
#
# Both get the same identities: an admin; a scoped key with read on
# parity-read and write on parity-write (kind-aws's s3Actions grants); and
# a session key and issuer verifying Pod Identity session tokens (kind-aws's
# s3IAMConfig). The restart case restarts the target on its data. It fails
# unless cases passed, the restart case among them, so a run that ran
# nothing never reads as green. Everything it starts is named
# scratch-s3parity-* and removed on exit.
set -euo pipefail

# kind-aws addons/stack/s3.go SeaweedFSImage: move the two together.
SEAWEEDFS_IMAGE=chrislusf/seaweedfs:4.57
ISSUER=kind-aws

repo=$(cd "$(dirname "$0")/../../.." && pwd)

restart() { # restart <target> <work>: S3_PARITY_RESTART's command
	local target=$1 work=$2
	case $target in
	gateway)
		kill "$(cat "$work/gateway.pid")"
		while kill -0 "$(cat "$work/gateway.pid")" 2>/dev/null; do sleep 0.2; done
		start_gateway "$work"
		;;
	seaweedfs) docker restart "$(cat "$work/container")" >/dev/null ;;
	esac
}

start_gateway() {
	local work=$1
	# shellcheck disable=SC2046 # the auth flags are words
	"$work/gateway" -listen "127.0.0.1:$(cat "$work/port")" -services s3 -data-dir "$work/data" \
		$(cat "$work/authflags") >>"$work/gateway.log" 2>&1 &
	echo $! >"$work/gateway.pid"
}

if [ "${1:-}" = _restart ]; then
	shift
	restart "$@"
	exit 0
fi

target=${1:?usage: run.sh gateway|seaweedfs}
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/scratch-s3parity-XXXXXX")
container=""
volume=""
cleanup() {
	if [ -f "$work/gateway.pid" ]; then kill "$(cat "$work/gateway.pid")" 2>/dev/null || true; fi
	if [ -n "$container" ]; then docker rm -f "$container" >/dev/null 2>&1 || true; fi
	if [ -n "$volume" ]; then docker volume rm "$volume" >/dev/null 2>&1 || true; fi
	rm -rf "$work"
}
trap cleanup EXIT

rand() { openssl rand -hex 32 | tr -d '\n' | cut -c1-"$1"; }
upper() { tr '[:lower:]' '[:upper:]'; }
admin_key="AKIA$(rand 16 | upper)"
admin_secret=$(rand 40)
scoped_key="AKIA$(rand 16 | upper)"
scoped_secret=$(rand 40)
session_key=$(openssl rand -base64 32)
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
echo "$port" >"$work/port"

auth=1
case $target in
gateway)
	go build -o "$work/gateway" "$repo/cmd/gateway"
	mkdir -p "$work/data"
	cat >"$work/auth.json" <<EOF
{
  "identities": [
    {"name": "admin", "accessKeyId": "$admin_key", "secretAccessKey": "$admin_secret", "admin": true},
    {"name": "scoped", "accessKeyId": "$scoped_key", "secretAccessKey": "$scoped_secret",
     "read": ["parity-read"], "write": ["parity-write"]}
  ],
  "sessions": {
    "issuer": "$ISSUER", "key": "$session_key",
    "policies": {"kind-aws-pod-identity": {"Version": "2012-10-17", "Statement": [
      {"Effect": "Allow", "Action": ["s3:*"], "Resource": ["arn:aws:s3:::*", "arn:aws:s3:::*/*"]}]}}
  }
}
EOF
	echo "-auth sigv4 -auth-config $work/auth.json" >"$work/authflags"
	start_gateway "$work"
	sleep 1
	if ! kill -0 "$(cat "$work/gateway.pid")" 2>/dev/null; then
		if grep -q "not available in this build yet" "$work/gateway.log"; then
			# Until -auth sigv4 is wired to localiam, the gateway runs open
			# and the suite skips the cases about refusals.
			echo "::warning::-auth sigv4 is not available in this build; the gateway runs without auth"
			: >"$work/authflags"
			auth=0
			start_gateway "$work"
		else
			cat "$work/gateway.log"
			exit 1
		fi
	fi
	;;
seaweedfs)
	mkdir -p "$work/config"
	# kind-aws's identities file (-s3.config): the admin, and the scoped key
	# with s3Actions' grants.
	cat >"$work/config/s3.json" <<EOF
{"identities": [
  {"name": "admin", "credentials": [{"accessKey": "$admin_key", "secretKey": "$admin_secret"}],
   "actions": ["Admin", "Read", "Write", "List", "Tagging"]},
  {"name": "scoped", "credentials": [{"accessKey": "$scoped_key", "secretKey": "$scoped_secret"}],
   "actions": ["List:parity-read", "List:parity-write", "Read:parity-read", "Read:parity-write", "Write:parity-write"]}
]}
EOF
	# kind-aws's IAM config (-s3.iam.config): stateless session verification.
	cat >"$work/config/iam.json" <<EOF
{
  "policies": [{"name": "kind-aws-pod-identity", "document": {"Version": "2012-10-17", "Statement": [
    {"Effect": "Allow", "Action": ["s3:*"], "Resource": ["arn:aws:s3:::*", "arn:aws:s3:::*/*"]}]}}],
  "policy": {"defaultEffect": "Deny"},
  "roles": [],
  "sts": {"issuer": "$ISSUER", "maxSessionLength": "12h", "signingKey": "$session_key", "tokenDuration": "1h"}
}
EOF
	chmod -R a+rX "$work/config"
	container="scratch-s3parity-seaweedfs-$$"
	volume="scratch-s3parity-seaweedfs-$$"
	echo "$container" >"$work/container"
	docker volume create "$volume" >/dev/null
	# kind-aws's arguments, plus -s3.domainName for virtual-hosted requests
	# to <bucket>.localhost, which kind-aws's clients do not send.
	docker run -d --name "$container" -p "127.0.0.1:$port:8333" \
		-v "$volume:/data" -v "$work/config:/etc/seaweedfs:ro" \
		"$SEAWEEDFS_IMAGE" server -dir=/data -s3 -s3.config=/etc/seaweedfs/s3.json \
		-s3.iam.config=/etc/seaweedfs/iam.json -s3.port=8333 -volume.max=0 -s3.domainName=localhost >/dev/null
	;;
*)
	echo "unknown target $target (gateway or seaweedfs)" >&2
	exit 2
	;;
esac

export S3_PARITY_ENDPOINT="http://localhost:$port"
export S3_PARITY_TARGET="$target"
export S3_PARITY_AUTH="$auth"
export S3_PARITY_ADMIN_KEY="$admin_key" S3_PARITY_ADMIN_SECRET="$admin_secret"
export S3_PARITY_SCOPED_KEY="$scoped_key" S3_PARITY_SCOPED_SECRET="$scoped_secret"
export S3_PARITY_SESSION_KEY="$session_key" S3_PARITY_SESSION_ISSUER="$ISSUER"
export S3_PARITY_RESTART="$repo/internal/s3/parity/run.sh _restart $target $work"
if command -v aws >/dev/null; then export S3_PARITY_AWS_CLI=1; fi

log="${S3_PARITY_LOG:-$work/test.log}"
status=0
(cd "$repo" && go test -count=1 -timeout 15m -v -run 'TestParity$' ./internal/s3/parity/) 2>&1 | tee "$log" || status=$?
if [ "$status" -ne 0 ]; then
	if [ -n "$container" ]; then docker logs --tail 200 "$container" 2>&1 | sed 's/^/seaweedfs: /' || true; fi
	if [ -f "$work/gateway.log" ]; then tail -200 "$work/gateway.log" | sed 's/^/gateway: /'; fi
	exit "$status"
fi

passed=$(grep -c -- '--- PASS: TestParity/.*/' "$log" || true)
skipped=$(grep -c -- '--- SKIP: TestParity/' "$log" || true)
echo "S3 parity against $target: $passed cases passed, $skipped skipped"
grep -- '--- SKIP: TestParity/' "$log" || true
if [ "$passed" -eq 0 ]; then
	echo "::error::no S3 parity case passed against $target"
	exit 1
fi
grep -q -- '--- PASS: TestParity/Durability/SurvivesRestart' "$log" ||
	{ echo "::error::the restart case did not pass against $target"; exit 1; }
if [ "$auth" = 1 ]; then
	grep -q -- '--- PASS: TestParity/Auth/StaticKeyScoped' "$log" ||
		{ echo "::error::the auth cases did not run against $target"; exit 1; }
fi
