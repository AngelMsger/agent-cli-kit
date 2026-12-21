# Family CLI Contract Reference

This document is the concise, version-matched contract reference bundled with
`agent-cli-kit`. Coding agents working on a family CLI in a standalone or
offline environment can read it directly from the pinned Go module cache
(`go list -m -f '{{.Dir}}' github.com/angelmsger/agent-cli-kit`) without
cloning `agent-clis-workspace`.

Workspace topology, sibling inventories, cross-repository alignment procedures,
release authorization, and long-form architecture guides stay in
[agent-clis-workspace](https://github.com/AngelMsger/agent-clis-workspace)
(`AGENTS.md`, `docs/agent-facing-cli-best-practices.md`,
`docs/building-an-agent-facing-cli.md`, and
`docs/event-driven-agent-integration.md`).

## 1. Shared package boundaries

`agent-cli-kit` owns `errors`, `output`, `transport`, `cliflags`, `update`,
`credstore`, `auth`, `config`, `reuse`, `skill`, `terminal`, and `doctor`.

- Fix shared-package defects in `agent-cli-kit`, never by patching a CLI-local
  copy.
- Keep `pkg/errors` and `pkg/transport` as thin re-exports installing the CLI's
  hints (`errors.SetGuidance`) and `User-Agent`.
- Keep `internal/auth` and `internal/config` as thin product registrations
  (schemes, fields, wording, YAML shape, and setup wizard) over the kit engines.
- Never commit a `replace` directive to a CLI's `go.mod`. Use a workspace
  `go.work` locally and verify pinned builds with `GOWORK=off go test ./...`.

## 2. Streams, envelopes, and pagination (`output`)

- `stdout` carries machine-readable data only; `stderr` carries structured
  errors, diagnostics, and `_notice` records.
- JSON collections use the `{items, next, has_more}` envelope pinned by
  `output/wire_test.go`.
- NDJSON writes item rows only on `stdout`. After every row succeeds, an
  incomplete page emits one compact `_notice.pagination` object on `stderr`
  carrying `next`, `has_more`, and a continuation hint naming the command's
  actual flag (`Options.NextFlag`, default `--cursor`).
- Retain `_notice.pagination` for empty filtered pages and `--fields`
  projections; omit it on completed pages and after any `stdout` write failure.
- Preserve projected literal dot keys and exact numeric JSON tokens (no lossy
  `float64` round-trips).

## 3. Errors, exit codes, redirects, and write outcomes (`errors`, `transport`, `doctor`)

- Every failure emits the structured JSON error envelope (`category`, `code`,
  `message`, `hint`, `next_steps`, `retryable`) with the kit's stable exit code
  map (0–11).
- Decode only 2xx responses. Report any 3xx with `errors.WithRedirect`, exposing
  only the redirect target's scheme and host (never path or query) and naming
  the setting to check. Map `doctor` checks through `doctor.Status`,
  `doctor.RecoveryScope`, and `doctor.Detail` so redirects report as
  `redirected`.
- Only reads follow redirects, and only when the next hop preserves the request.
  Mark body-carrying read endpoints (such as POST search/query) with
  `transport.AsRead(ctx)`. Never mark a mutating request as a read.
- Route write errors through `errors.FromWrite` with a `WriteTarget` describing
  bounded read-only verification commands (shell-quoted with `errors.ShellArg`).
  Definite pre-write refusals pass through; uncertain outcomes become
  non-retryable read-before-retry guidance. Use `errors.WriteSucceeded` and
  `errors.MissingWriteIdentity` when a write succeeded but post-write reading or
  ID extraction failed — preserve known identity and never advise blind replay.
- Every command advertised in `next_steps` must exist in the CLI's command tree.

## 4. Safety posture and non-interactive prompts (`errors`, `terminal`)

- Every mutating command supports `--dry-run`, sharing the same request builder
  as the live write so previews cannot drift from execution.
- Session read-only posture (`defaults.read_only` or `<CLI>_READ_ONLY`) wraps
  the client and blocks every mutating method before network or external I/O
  using `errors.ReadOnlyBlocked` (`READONLY_BLOCKED`, category `permission`,
  exit 5). `--dry-run` remains allowed under read-only mode, and `--allow-writes`
  overrides the posture for one invocation.
- Prompt only when `terminal.Is(stdin)` is true (character-device checks alone
  misclassify `/dev/null`). In non-interactive runs, return a structured error
  naming the flag that supplies the missing input or confirmation.

## 5. Configuration, presets, credentials, and login reuse (`config`, `auth`, `credstore`, `reuse`)

- Keep public team service presets separate from personal credentials.
  `config set-context` must remain offline and credential-store-free, resolve
  the named destination, preserve unrelated contexts and personal usernames,
  and share one merge path for dry-run and apply.
- Personal login must verify the complete service URL before writing secrets and
  persist both identity and secret. Never request a credential-acquisition guide
  URL with credentials attached.
- `auth reuse` delegates selection to the kit's `reuse` package. Never copy
  secrets, infer identity from environment variables, activate a context, or
  replace a working login automatically. Prefer long-lived credentials over
  browser sessions and preserve operational failures.
- Contexts sharing a host and scheme share a stored secret: delete stored
  secrets only after config persistence succeeds and only when no remaining
  context resolves the same credential key (`auth logout` is the explicit
  exception).
- Handle `*credstore.PartialSaveError`, `*credstore.StoreAccessError`, and
  `Delete` failures honestly without echoing raw OS keychain diagnostics.
  `credstore` probes macOS for a default keychain and Linux/Unix for an existing
  D-Bus session with a Freedesktop Secret Service `login` or `default`
  collection before falling back to the `0600` credentials file, while still
  surfacing `*credstore.StoreAccessError` when a configured bus or keychain is
  blocked. Keep the empty keychain markers with the config directory. A
  missing provider cannot confirm replacement or deletion of a marked
  account. Retry in the original keychain session. For older unmarked
  accounts, a headless operation covers only the file.
  Tests that run against `credstore.NewStore` should call
  `credstore.MockInit` / `credstore.MockInitWithError` (or supply a `Backend`
  via `credstore.NewStoreWithBackend`) so they bypass platform availability
  probes deterministically.

## 6. Discoverability and companion Skill (`skill`)

- Every non-trivial identifier accepted by a command must be discoverable via
  another command in the same CLI (or parsed from a pasted product URL), and
  missing-input errors must list that discovery command in `next_steps`.
- Keep the embedded companion Skill synchronized with commands, flags, aliases,
  output fields, safety gates, and product limitations in the same change.
- Bump Skill frontmatter `version` and its handshake declaration together; keep
  `skill status` and `skill.Inspect` aligned so version drift is detectable.
- Keep maintained documentation, source comments, and commits in English.
