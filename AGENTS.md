# Agent Guide

<!-- fx:begin workspace-context -->
## Workspace context

This repository is a shared Go package library for the agent-clis family.
Canonical workspace hub: [agent-clis-workspace](https://github.com/AngelMsger/agent-clis-workspace).

If no parent workspace `AGENTS.md` (marked `fx:derived`) is active in this session, discover workspace rules in order:

1. **Sibling hub checkout** (cloud or multi-repo workspace): if `agent-clis-workspace` is mounted alongside this repository (for example `../agent-clis-workspace`), read `AGENTS.md`, `docs/agent-facing-cli-best-practices.md`, `docs/building-an-agent-facing-cli.md` directly from it. If mounted under another name, identify the hub by its Git remote.
2. **Remote hub or standalone guardrail**: if the local rules are unavailable and network or code-host access is available, consult [agent-clis-workspace](https://github.com/AngelMsger/agent-clis-workspace) (`AGENTS.md`, `docs/agent-facing-cli-best-practices.md`, `docs/building-an-agent-facing-cli.md`) before changing cross-repository contracts; when working offline without sibling repositories, report any unverified cross-repository alignment scope in the handoff.

Standalone invariants:
- Keep maintained documentation, code comments, and commits in English.
- Fix shared kit packages in agent-cli-kit rather than local copies or go.mod replace directives.
- Preserve family stdout/stderr separation, list and error envelopes, exit codes, --dry-run, read-only posture, and Skill sync contracts.
<!-- fx:end workspace-context -->

This file is the canonical instruction source for coding agents working in
`agent-cli-kit`.

## What this is

Shared Go packages used by every CLI in the AngelMsger family. A change here
reaches every family CLI at once, so it is reviewed as a change to all of them.
Workspace governance, sibling inventories, and long-form design principles live
in [agent-clis-workspace](https://github.com/AngelMsger/agent-clis-workspace);
this repository holds the shared packages plus the concise, version-matched
[`docs/cli-contract.md`](docs/cli-contract.md) digest distributed inside the Go
module for standalone and offline coding agents.

## Ground rules

- **No business product coupling.** No CLI names, business-product branches,
  binaries, environment variables or commands in package implementations. A CLI
  passes them through options, constructor arguments or hooks such as
  `errors.SetGuidance`. The shared Skill agent-directory IDs are integration
  metadata, not business-product branches; see the [package boundaries](README.md#skill-read-core).
- **Defaults keep current behavior.** Behavior that only some CLIs have is
  opt-in. A CLI that adopts a new kit version must not change what its users
  see unless it turns something on.
- **The wire format is a contract.** The `wire_test.go` files pin the JSON that
  CLIs print and agents parse. A change there is a breaking change for every
  CLI; make it only on purpose, note it in `CHANGELOG.md`, and update each
  CLI's docs.
- **Fix once, here.** When a bug in a shared package shows up in one CLI, fix
  it in the kit, then bump the kit in every CLI. Do not patch a CLI's copy.
- **Keep packages independent.** A package imports another kit package only
  when it must (for example `output` uses `errors`). No package imports a CLI.

## Test ownership

`output/wire_test.go` owns exact serialized bytes; `output/pagination_test.go`
owns the pagination behavior matrix, including destination, completion and
writer-failure ordering. Extend that matrix for another pagination case instead
of creating a second family suite. `output/family_test.go` retains independent
non-pagination contracts. CLI integration tests still own command wiring and
backend cursor replay. Keep distinct behavior assertions when consolidating tests.

## Regression boundaries

- Keep projected JSON keys unchanged, including literal dot paths; table
  rendering reads those projected keys. Preserve numeric JSON tokens without
  converting precise integers through `float64`.
- Redirect guards retain a bounded hop count, and policy rejections are not
  transient failures. Only reads follow a redirect, and only to the same
  request (a read with a body never becomes a bodyless GET); a write's
  redirect is returned to the caller, whichever Doer followed it. `AsRead` marks a request that only
  reads whatever its method; never mark one that can change state. Retry
  requests with bodies only when they are replayable.
- Credential save success must not hide an older credential in another backend.
  An inaccessible keychain is not evidence that its account is missing. On Linux
  and Unix, `credstore` probes for an existing session D-Bus (never spawning
  `dbus-launch`) and a Freedesktop Secret Service `login` or `default`
  collection before routing to the `0600` fallback file; an unreachable
  configured bus or denied Secret Service remains `*credstore.StoreAccessError`.
  Preserve per-account keychain markers across sessions. Only a confirmed
  deletion or absence permits clearing one. Keep fresh headless file access
  working and test replacement of an existing file with broad permissions.
  Report partial saves and failed deletes honestly, preserve absent-account
  deletion idempotence, and never echo raw backend diagnostics containing
  secrets.

## Before you push

```sh
gofmt -l .
go vet ./...
GOOS=darwin go vet ./...
GOOS=windows go vet ./...
GOOS=freebsd CGO_ENABLED=0 go vet ./...
go test ./...
go mod tidy
```

`credstore` has Linux/Unix D-Bus, macOS, Windows, and unsupported-platform code
paths; vet all four before pushing, since Linux tests do not compile the other
build tags.

## Releasing

Tag `vX.Y.Z` on `main` after CI is green, and add the release to
`CHANGELOG.md`. Then bump the version in each CLI's `go.mod`. During local
cross-repo work, use a `go.work` file at the workspace root instead of a
`replace` directive, so nothing workspace-specific is committed to a CLI.
