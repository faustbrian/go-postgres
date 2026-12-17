# Contributing

## Before Editing

1. Read [`AGENTS.md`](AGENTS.md) and the affected package's docs.
2. Run the affected package's deterministic tests as described below.
3. Identify dependants among this repository's modules (`.`, `examples/migrations`).
4. Preserve unrelated work and generated/corpus provenance.

## Changes

Keep commits focused and conventional. Update every affected changelog with
the behavior and migration impact. Public API changes require compatibility
evidence and documentation. Specification behavior requires a decision record,
fixture coverage, and interoperability evidence.

New direct dependencies and dependency updates must follow the
[dependency governance policy](AGENTS.md#dependencies-and-supply-chain). Package-local
update bots are forbidden; the root policy owns every module and action update.

Specification-backed changes must follow the
[specification governance contract](AGENTS.md#design), update
the affected stable decision entries, and complete the Specification Decisions
section of the pull request template. An unresolved interpretation or stale
source pin is release-blocking; peer behavior cannot silently select policy.

Mutation testing is optional and local, not a pull-request prerequisite.

Do not add package-local workflows, permanent replacements, machine-specific
paths, bypass flags, broad mutation exclusions, or aggregate quality metrics
that hide a failing package.

## Verification

Classify changes under [proportional assurance](AGENTS.md#scope-and-verification).
Universal exact-percentage acceptance is replaced by behavioral risk review.
The final cancellation guards remain intact even when their precise race
windows lack deterministic public synchronization.

Use the Go version in `.go-version` for verification; the module/API minimum
remains Go 1.27.0. An isolated checkout needs no sibling repositories. Begin
with deterministic tests and one active target when its hostile configuration
boundary changes, using a disposable cache for each session:

```bash
(
  set -eu
  GOCACHE="$(mktemp -d)"
  export GOCACHE
  trap 'rm -rf "${GOCACHE}"' EXIT
  GOWORK=off go test ./...
  GOWORK=off go test . -run '^$' -fuzz '^FuzzPrepareConfig$' -fuzztime=2s -timeout=2m
)
```

The deterministic command executes fuzz seeds/corpus, not active fuzzing.
It omits the `integration` tag and does not qualify PostgreSQL behavior.

`scripts/check.sh` runs the same checks as CI for the root module and
`examples/migrations`: `go vet`, `go test` (with `-race` for the root module),
the glippy lint configured in `.glippy.toml`, govulncheck and gosec. `go vet`
and `go test` use the `integration` build tag, so the root PostgreSQL tests
start disposable containers and need a working Docker daemon. Tool versions
are pinned in `tools/go.mod`, so the Go toolchain and Docker are the only
prerequisites. Run one step with `scripts/check.sh test` (or `vet`, `lint`,
`vuln`, `gosec`). `API_BASE=<commit> scripts/check.sh api` fails on
incompatible root-module API changes since that commit; CI runs it against
the pull request's base. CI also runs `scripts/check-docs.sh` and a
10000-iteration fuzz smoke for each of the five fuzz targets.

The root race tests prove one underlying cleanup across independent caller
cancellation, then reject acquire/ping/readiness before any backend work after
shutdown. These stub-pool assertions are not live SQL/isolation/locking proof.
Run `scripts/check-go-safety.sh` to check the prohibition of unsafe, cgo and
go:linkname. CI does not run a PostgreSQL-major matrix; select real
integration versions with `POSTGRES_VERSION` when those contracts change.
Report unavailable or failing commands.

glippy accepts the existing findings recorded in each module's
`.glippy-baseline.json`; new findings fail. Fix a finding, or suppress it
inline with `//glippy:ignore <rule> <reason>`. Secret scanning runs gitleaks
with `.gitleaks.toml`; reviewed false positives go in `.gitleaksignore` as
exact finding fingerprints.

## Adding A Module

Follow [repository structure policy](AGENTS.md#repository-structure). New modules
require an explicit purpose, ownership boundary, dependency review, full
quality gates, documentation, changelog, license, security policy and
compatibility plan.
