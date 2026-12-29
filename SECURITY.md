# Security Policy

## What localaws is, and is not

localaws is a **test tool**. It answers AWS APIs (S3, SQS, SNS, DynamoDB, Secrets Manager, SSM, STS and
IAM) on one port so that code written for AWS runs on a laptop or in CI without an AWS account.

It is **not** a secure store or an access-control system:

- **Credentials are never checked.** Any access key and any signature are accepted, and every request lands
  in account `000000000000`. Anyone who can reach the port can read and change everything.
- **IAM policies are stored, never enforced.** An IAM resource in localaws decides no request.
- **Everything is plain HTTP and in memory.** Secrets Manager secrets, SSM parameters and S3 objects are held
  unencrypted in the process and lost when it stops.
- `localaws start` publishes the port on the host (the AWS pack binds it to `127.0.0.1` on Docker); on
  Kubernetes the gateway also runs in a cluster on this machine.

Run it in local and CI environments only, on networks you control. Never expose it to the internet, and never
put real credentials or real data in it.

## Reporting a vulnerability

Report privately through **Security → Report a vulnerability** on this repository, not in a public issue. A
report that localaws can be made to reach a real AWS endpoint, run code, or read files outside its own state
is the kind this is for. That it accepts any credentials is by design (above).

## Supported versions

Only the latest release receives fixes.

## Verifying a release

Releases are signed with [cosign](https://github.com/sigstore/cosign) keyless signing: the signature is tied
to the GitHub Actions workflow that built the release, not to a key someone could leak.

Each tag's release is built by `.github/workflows/release.yml`, which runs the shared release workflow in
[blairham/.github](https://github.com/blairham/.github) (`.github/workflows/go-release.yml`). The signing
identity is that shared workflow; the certificate also names this repository and the commit the tag points
at, and the commands below check all three.

**Downloads.** `checksums.txt` is signed; it lists the digest of every archive. Verify the signature, then
the archives against it:

```sh
VERSION=v0.0.0
cosign verify-blob \
  --certificate-identity-regexp '^https://github\.com/blairham/\.github/\.github/workflows/go-release\.yml@' \
  --certificate-github-workflow-repository localcloud-io/localcloud-aws \
  --certificate-github-workflow-sha "$(gh api "repos/localcloud-io/localcloud-aws/commits/$VERSION" --jq .sha)" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle checksums.txt.sigstore.json checksums.txt
sha256sum --check --ignore-missing checksums.txt
```

**Build provenance.** Every archive carries SLSA build provenance: which workflow run, commit and tag
produced it. It is in GitHub's attestation store and attached to the release as
`localcloud-aws-$VERSION.intoto.jsonl`:

```sh
gh attestation verify localcloud-aws_Linux_x86_64.tar.gz --repo localcloud-io/localcloud-aws \
  --signer-workflow blairham/.github/.github/workflows/go-release.yml
```

**Images.** Each published image is signed by digest:

```sh
cosign verify "ghcr.io/localcloud-io/localcloud-aws:${VERSION#v}" \
  --certificate-identity-regexp '^https://github\.com/blairham/\.github/\.github/workflows/go-release\.yml@' \
  --certificate-github-workflow-repository localcloud-io/localcloud-aws \
  --certificate-github-workflow-sha "$(gh api "repos/localcloud-io/localcloud-aws/commits/$VERSION" --jq .sha)" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

It also carries SLSA build provenance, stored in ghcr.io beside it and in the repository's attestations.
The subject is the multi-arch index, so check it by tag (image tags carry no `v`):

```sh
gh attestation verify "oci://ghcr.io/localcloud-io/localcloud-aws:${VERSION#v}" \
  --repo localcloud-io/localcloud-aws \
  --signer-workflow blairham/.github/.github/workflows/go-release.yml
```
