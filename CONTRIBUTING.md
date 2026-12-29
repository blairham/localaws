# Contributing

Thank you for considering a contribution. Please read this before opening a pull request.

## Two rules for the server

1. **The server is stdlib only.** `internal/gateway` and the services under it import the standard library
   and each other, nothing else; `go list -deps ./internal/gateway` must show no Kubernetes or kind package.
   Only the AWS pack (`awspack/`, `cmd/pack`) imports Kubernetes packages.
2. **The real AWS SDK is the test.** Every operation is proven by `internal/gateway/sdk_test.go` driving it
   with the AWS SDK for Go, and the test fails on any SDK warning. An operation the SDK cannot use is not
   done, whatever its own unit tests say. Never answer an operation that is not implemented with a made-up
   success: return the error the SDK expects.

## The Contributor License Agreement

Contributions require a signed CLA; the text is in [`CLA.md`](CLA.md).

**Why.** The project may need to offer different licensing terms in future. That is only possible if one
party can license the whole work, and copyright in a contribution stays with its author unless licensed
onward.

The CLA does **not** take your copyright. You keep it; you grant a license broad enough to include
sublicensing, and you affirm the work is your own, including that no employer holds rights to it.

## Practical

- Open an issue before a large change, so the design can be agreed first.
- Work on a branch and open a pull request against `main`.
- Commit messages explain the **why**, not a restatement of the diff.
- **The pull request title is a [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/)**,
  and it is the changelog entry and the version bump: the repository squash-merges with the title as the
  commit subject, and release-please reads the subjects. The required **PR title** check fails one that is
  not.

  | Title | Bump | [`CHANGELOG.md`](CHANGELOG.md) |
  |---|---|---|
  | `feat!:` / `fix!:` (any type with `!`) | minor before 1.0, then major | Breaking Changes |
  | `feat:` | minor | Added |
  | `fix:` (a compatible security fix too) | patch | Fixed |
  | `perf:` / `revert:` | patch | Performance / Reverted |
  | `docs:` `ci:` `build:` `refactor:` `test:` `chore:` `style:` | none | hidden |

  The text after the colon is the entry, so write it for someone upgrading. A `BREAKING CHANGE: …` footer in
  the PR body also marks it breaking. Before 1.0 a breaking change bumps the minor version; it never makes
  1.0.0 by itself.
- **Releases are release-please's.** Every merge updates one standing pull request,
  `chore(main): release X.Y.Z`, with the next version and its `CHANGELOG.md` section. Merging it is the
  release: it tags `vX.Y.Z`, and `release-please.yml` calls `release.yml` to publish the archives, the
  image and the Homebrew formula. Never tag by hand. `Release-As: X.Y.Z` in a PR body forces a version.
- Commits must be signed.
- Every `.go` file carries the two-line SPDX header; the pre-commit hook fails without it.
- `pre-commit install` once per checkout. The hooks format, lint, scan for secrets and check for vulnerable
  dependencies on every commit; never bypass them with `--no-verify`.
- `go test -race ./...` must pass, and new behavior needs a test.
- Tests use AWS's **published** example credentials (`AKIDEXAMPLE`). Never commit anything from a real
  account.

Please also read the [Code of Conduct](CODE_OF_CONDUCT.md). Security issues go through
[SECURITY.md](SECURITY.md), never a public issue.
