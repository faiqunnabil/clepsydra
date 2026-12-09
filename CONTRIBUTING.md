# Contributing to Clepsydra

Thanks for your interest. This document explains how to set up the project and what a pull request needs before it can be merged.

## Development setup

You need:

- Go 1.26 or newer; each `go.mod` names a patched toolchain, which `go` downloads when yours is older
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

- **The core module has no dependencies.** `github.com/gopolis/clepsydra` must not have any `require` in `go.mod`, including for tests. Third-party dependencies belong in satellite modules such as `redisstore` or `grpcgate`, and each new one needs a justification in the pull request.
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

Every pull request gets an API report in the "API diff" job summary: changes against the base branch and since the last release baseline in `api/`.

## Releasing

1. Move the `Unreleased` entries in CHANGELOG.md to a new version section and merge it.
2. Tag the core on `main` (`vX.Y.Z`) and push the tag. The release workflow tests the module, publishes the GitHub release from the changelog section and warms the module proxy.
3. Update every satellite module's `require` of the core to the new version, merge, then tag `redisstore/vX.Y.Z`, `grpcgate/vX.Y.Z` and `prom/vX.Y.Z` on that merge.
4. Store the new API baseline for each released module:

   ```sh
   cd <module> && apidiff -m -w <repo>/api/<name>.vX.Y.Z <module path>
   ```

A satellite can also be released on its own, for example to raise a vulnerable dependency. Give it a changelog section headed `## [<module>/X.Y.Z]`; the release workflow takes a satellite tag's notes from that section and falls back to the shared `## [X.Y.Z]` section of a joint release.

## Maintenance

- When Go ships a patch release, raise the `toolchain` line of every `go.mod` (`go mod edit -toolchain=goX.Y.Z`). Scanners read the standard library version from it, so a stale line reports fixed vulnerabilities. Keep the `go` line at the oldest supported release.
- Tools run with `go install` or `go run` in workflows and the Makefile are pinned to exact versions. Dependabot does not update them; raise them by hand.

## Code of conduct

This project follows the [Contributor Covenant](CODE_OF_CONDUCT.md).
