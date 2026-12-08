# Contributing to Clepsydra

Thanks for your interest. This document explains how to set up the project and what a pull request needs before it can be merged.

## Development setup

You need:

- Go 1.26 or newer
- [golangci-lint](https://golangci-lint.run/) v2
- [lefthook](https://github.com/evilmartians/lefthook) for Git hooks
- GNU Make
- Docker, only for integration tests of the Redis store

Install the Git hooks once after cloning:

```sh
make hooks
```

The hooks format staged Go files, lint new issues, validate the commit message and run the race-enabled test suite before pushing.

## Common tasks

| Command | What it does |
|---|---|
| `make fmt` | Format code with gofumpt and goimports |
| `make lint` | Run golangci-lint and check that `go.mod` is tidy |
| `make test` | Run the test suite |
| `make test-race` | Run the test suite with the race detector (needs cgo) |
| `make cover` | Print total test coverage |
| `make vuln` | Run govulncheck |

## Project rules

- **The core module has no dependencies.** `github.com/faiqunnabil/clepsydra` must not have any `require` in `go.mod`, including for tests. Third-party dependencies belong in satellite modules such as `redisstore` or `grpcgate`, and each new one needs a justification in the pull request.
- **No allocations on the hot path.** Changes to GCRA, stores, `Limiter`, `Shedder` or `Gate` must keep the `testing.AllocsPerRun` tests at zero.
- **No goroutines in the core.** The core package never starts background goroutines.
- **Use the standard `time` package.** Do not add clock interfaces; tests use `testing/synctest`.
- **Document every exported identifier.** Each `.go` file starts with `// SPDX-License-Identifier: Apache-2.0`.
- **Tests come with the change.** New logic and error paths need tests. Coverage of core, `memstore` and `httpgate` stays at or above 90%.

## Commits and pull requests

- Work on a branch named `feat/<slug>`, `fix/<slug>`, `chore/<slug>`, `refactor/<slug>`, `docs/<slug>` or `test/<slug>`.
- Commits are atomic and use a single-line [Conventional Commits](https://www.conventionalcommits.org/) message, for example `feat(memstore): add sharded store`.
- A pull request may contain many commits. Describe what changed, why, how it was tested and anything a reviewer should look at closely.
- User-visible changes get an entry under `Unreleased` in [CHANGELOG.md](CHANGELOG.md).

## Versioning

Clepsydra follows [Semantic Versioning](https://semver.org/). While on v0.x, patch releases never break the API; breaking changes only land in minor releases, with a migration note in the changelog.

## Code of conduct

This project follows the [Contributor Covenant](CODE_OF_CONDUCT.md).
