<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# ADR-0003: Hand-written command dispatch and contract

- **Status**: Accepted
- **Date**: 2026-12-18
- **Authors**: Lusoris

## Context

`pertica` (Latin *pertica*, pronounced `PER-ti-ka`, the measuring rod of Roman
land surveyors) is invoked as a subprocess by the controller's planning
scripts, which call subcommands such as `pertica ev`, `pertica run`,
`pertica status --json`, `pertica frontier`, `pertica waiting`,
`pertica forge`, `pertica ledger`, `pertica slack`, and `pertica publish` and
parse their standard output, standard error, and exit codes directly.

Adopting a third-party CLI framework or Go's `flag` package for twelve fixed
subcommands would add external dependencies or shift flag-ordering rules, error
prefixes, help-flag exit codes, and usage text that callers expect. Breaking
CLI flags, output schemas, exit codes, or the exported `pertica` and `plan` Go
packages breaks automation consumers.

## Decision

Route and validate CLI commands with a hand-written dispatcher in
`cmd/pertica/main.go` using neither `flag` nor an external CLI framework, and
hold the CLI contract and Go library surface stable:

- **Execution harness, deadlines, and streams (`cmd/pertica/main.go`)**: `main`
  delegates to `execute(args, stdin, stdout, stderr) int`, which attaches a
  `commandTimeout` (`10 * time.Minute`) `context.Context` (`forgeCommand` in
  `cmd/pertica/forge.go` narrows forge runs to `forgeRunTimeout` =
  `5 * time.Minute`), binds `stderr` to the context via `withStderr` and
  `commandStderr`, and bounds `pertica ev` standard-input reads to
  `maxStdinBytes` (16 MiB) (`evCommand` in `cmd/pertica/main.go`,
  `TestEvFromStdin` in `cmd/pertica/ev_test.go`). Passing explicit `io.Reader`
  and `io.Writer` handles lets tests run commands in-process via `execOut`
  (`cmd/pertica/main_test.go`).
- **Declarative argument table and `handlers` map (`cmd/pertica/main.go`)**:
  `dispatch` calls `parseArgs`, `splitDir`, and `validArgs` against `argSpecs`
  (specifying whether `--dir` is required, `maxRest`, or an `exact` slice such
  as `["--json"]` for `status` and `["verify"]` for `archive`) and dispatches
  through `handlers` (`run`, `ev`, `status`, `snapshot`, `archive`, `frontier`,
  `waiting`, `forge`, `slack`, `ledger`, `publish`, `selftest`). Command-local
  parsers (`frontierCommand` in `cmd/pertica/main.go`, `forgeArgs` in
  `cmd/pertica/forge.go`, `ledgerCommand` in `cmd/pertica/ledger.go`,
  `slackArgs` in `cmd/pertica/slack.go`, `publishArgs` in
  `cmd/pertica/publish.go`) wrap bad arguments in `errUsage`.
- **Exit-code and `stderr` contract (`cmd/pertica/main.go`)**:
  - `0`: command succeeded (`TestParityWithReference` and `TestSelftestCommand`
    in `cmd/pertica/main_test.go`).
  - `1`: domain refusal, lock timeout, I/O failure, or `stderr` write error,
    printing `pertica: <error>\n` to `stderr`
    (`TestRunMismatchLeavesFilesUnwritten`,
    `TestRunRefusedEventLeavesFilesUnwritten`, `TestRunRefusesAppliedBeyondLog`,
    and `TestRunRefusesBadFiles` in `cmd/pertica/main_test.go`;
    `TestEvRefusesBadFieldTypes`, `TestEvChecksUnitsOnTheMergedNode`, and
    `TestEvRefusesDoneWithOpenDeps` in `cmd/pertica/validate_test.go`;
    `TestEvClosingStatesAndDoneGuard` and `TestEvSupersededValidation` in
    `cmd/pertica/closed_test.go`; `TestHeldLockMakesEvWaitAndFail` and
    `TestLockMarkInError` in `cmd/pertica/lock_test.go`).
  - `2`: usage error (`errors.Is(err, errUsage)`), printing `pertica: <error>\n`
    followed by the `usage` constant to `stderr` (`TestUsage` in
    `cmd/pertica/main_test.go`, `TestStatusRefuses` in
    `cmd/pertica/status_test.go`).
- **Stable consumer and library contract**: Subcommand outputs read by the
  controller's planning scripts—`run` reports (`cmd/pertica/run.go`), `ev`
  counts (`cmd/pertica/main.go`), `status --json` documents
  (`cmd/pertica/status.go`; `TestStatusParityWithReference`,
  `TestStatusFieldsAgree`, `TestStatusIsReadOnly`, and `TestStatusClosesCascade`
  in `cmd/pertica/status_test.go`), `frontier` and `waiting` tables
  (`cmd/pertica/rank.go`; `TestRankCommands` and `TestRankParityWithReference`
  in `cmd/pertica/rank_test.go`), `forge` and `ledger` proposals and `# <json>`
  summaries (`cmd/pertica/forge.go`, `cmd/pertica/ledger.go`;
  `TestForgeCommandDryRunAndApply` and `TestForgeArgsAndRepoMap` in
  `cmd/pertica/forge_test.go`, `TestLedgerProposals` and
  `TestLedgerApplyThenRerunProposesNothing` in `cmd/pertica/ledger_test.go`),
  `slack` and `publish` text and JSON outputs (`cmd/pertica/slack.go`,
  `cmd/pertica/publish.go`; `TestSlackCommand` in `cmd/pertica/slack_test.go`,
  `TestPublishCommand` in `cmd/pertica/publish_test.go`), and `snapshot` and
  `archive verify` lines (`cmd/pertica/snapshot.go`,
  `cmd/pertica/snapshot_test.go`)—plus the public `pertica` and `plan` APIs
  checked by `tools/apicompat/gate/main.go`
  (`.github/workflows/praetor-api.yml`), stay append-only. Replacing this
  hand-written CLI or breaking its command, output, or exit-code contract
  requires a new ADR superseding this record (`docs/adr/README.md`).

## Consequences

- **Positive**: `cmd/pertica` adds zero CLI framework dependencies (`go.mod`),
  applies one `commandTimeout` and one `0` / `1` / `2` exit-code contract across
  all commands (`cmd/pertica/main.go`), and supports fast in-process CLI tests
  through `execute` (`cmd/pertica/main_test.go`).
- **Positive**: The controller's planning scripts and Go package consumers rely
  on a stable command and library contract guarded by per-command tests and
  `tools/apicompat/gate/main.go`.
- **Negative**: Every subcommand and flag is parsed manually (`argSpecs` and
  `splitDir` in `cmd/pertica/main.go`, `forgeArgs`, `ledgerCommand`,
  `slackArgs`, `publishArgs`), with no generated shell completions, combined
  short flags, or dedicated `0`-exit help flag (unknown help flags hit
  `errUsage` and exit `2`).
- **Negative**: `splitDir` extracts `--dir` anywhere after the subcommand name,
  so a positional argument literally equal to `"--dir"` is treated as the
  folder flag; changing argument syntax or adopting a CLI library requires a
  superseding ADR.
