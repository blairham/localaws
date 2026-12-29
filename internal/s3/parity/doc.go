// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package parity is the S3 parity suite: the cases S3 must pass, as the
// SeaweedFS that kind-aws runs passes them, before localcloud-aws's S3
// replaces it. Every case drives a target with the real AWS SDK for Go v2.
//
// `go test ./internal/s3/parity` runs them against a gateway in the test
// process, on a data directory and with SigV4 auth. With S3_PARITY_ENDPOINT
// set they run against that endpoint instead, which is how CI's "S3 parity"
// job proves each case against both the gateway built from the tree and the
// oracle, SeaweedFS at the image kind-aws pins (scripts/s3-parity.sh):
//
//	S3_PARITY_ENDPOINT        http://localhost:PORT of the target
//	S3_PARITY_TARGET          gateway or seaweedfs (oracle-only skips key on it)
//	S3_PARITY_ADMIN_KEY       an access key allowed everything, and its
//	S3_PARITY_ADMIN_SECRET    secret
//	S3_PARITY_SCOPED_KEY      an access key with read on parity-read and
//	S3_PARITY_SCOPED_SECRET   write on parity-write, and its secret
//	S3_PARITY_SESSION_KEY     the base64 session key and issuer the target
//	S3_PARITY_SESSION_ISSUER  verifies Pod Identity session tokens with
//	S3_PARITY_RESTART         a shell command restarting the target on its data
//	S3_PARITY_AWS_CLI         1 to also round-trip with `aws s3 sync`
//	S3_PARITY_AUTH            0 for a target that checks no signatures
//
// A case that passes only on SeaweedFS is a gap in the gateway. A case
// SeaweedFS itself fails is skipped on the oracle alone, with the reason
// (oracleSkip).
package parity
