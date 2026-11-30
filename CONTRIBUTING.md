# Contributing to Gaia

Thanks for helping. Gaia is MIT licensed; by contributing you agree that your
contribution is licensed under the same terms.

## Build and test

You need the Go version pinned in `go.mod`. Every build runs with
`CGO_ENABLED=0`.

```sh
make verify      # gofmt -l, go vet ./..., staticcheck ./..., CGO_ENABLED=0 go test ./...
make build       # dist/gaia for this machine
make build-all   # the six release targets into dist/; fails if CGO is enabled
```

`make verify` must pass before a change is merged. CI runs it on Linux on
every pull request to `main`, with the user service test, the
cross-compile of every target, the vulnerability check and the licence
check, in one job. Nothing runs on a push to a branch or after a merge. A
pull request that changes only `.metis/` or Markdown files no test reads
(AGENTS.md, CLAUDE.md, OVERVIEW.md, the testdata READMEs) runs nothing;
README.md, SECURITY.md, CONTRIBUTING.md and `docs/` are read by tests and
still run CI. macOS is checked by the release workflow.

## Releases

A release is cut in two steps, both from `main` after the merged pull
request's CI passed; the release workflow checks the tagged commit itself:

1. Tag a release candidate, `vX.Y.Z-rc.1`, and push the tag. The release
   workflow builds, smoke-tests, signs and publishes it as a pre-release.
   The phase gate runs on that candidate. A fix means a new commit and
   `-rc.2`.
2. When the gate passes, tag the same commit `vX.Y.Z` and push the tag.
   The workflow refuses a release tag on a commit no candidate of that
   version was cut from (`scripts/release-guard.sh`). The release is a
   rebuild of the candidate's commit, not the same files: the binary
   carries its version.

Actions → release → Run workflow is a dry run: it builds and smoke-tests,
and signs and publishes nothing.

staticcheck is pinned as a Go tool in `go.mod`; `go tool staticcheck` runs
that version with no separate install.

## Rules for changes

- Package dependencies follow OVERVIEW.md §2.3: `host` and `node` use the
  leaf packages; a leaf imports only `internal/core` (`proxy → creds` is the
  one exception); `internal/metis` is imported only by `host` and
  `internal/ship` only by `node`. Gaia never imports Metis Go packages.
  `deps_test.go` enforces this.
- Every new direct dependency needs a line in the pull request saying why.
- Examples, fixtures and docs contain no real hostnames, accounts or
  credentials.
- Security issues go through [SECURITY.md](SECURITY.md), not public issues.
