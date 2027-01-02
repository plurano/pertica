<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# ADR-0001: Append-only event log under file lock

- **Status**: Accepted
- **Date**: 2026-12-18
- **Authors**: Lusoris

## Context

`pertica` (Latin *pertica*, pronounced `PER-ti-ka`, the measuring rod of Roman
land surveyors) maintains a local planning folder on disk with no server
daemon. Several processes read and update that folder at the same time:
concurrent `pertica` invocations and the controller's planning scripts, running
on Unix and Windows.

Without coordination and an append-only event record, concurrent writers
overwrite one another's changes (`cmd/pertica/lock_test.go`), readers observe
half-written graph or status files, and silent edits to earlier events corrupt
incremental status snapshots without leaving an audit trail.

## Decision

Store incoming plan changes in one append-only JSON-lines event log,
`dag-events.jsonl`, inside the planning folder beside the folded graph
`program-dag.json` and status snapshot `dag-status.json`
(`cmd/pertica/files.go`, `cmd/pertica/folder.go`):

- **Folder-confined I/O and atomic replacement**: Open, create, remove, and
  rename folder files through `os.OpenRoot` with `0600` permissions so names
  cannot escape the folder (`readBounded`, `openInFolder`, and `writeAtomic` in
  `cmd/pertica/files.go`; `TestReadBounded` and `TestWriteAtomic` in
  `cmd/pertica/ordered_test.go`). Replace `program-dag.json` and
  `dag-status.json` via per-process random `.new` temporary files (`O_EXCL`)
  synced and renamed over the destination (`writeAtomic` in
  `cmd/pertica/files.go`, `renameOver` in `cmd/pertica/rename_other.go` and
  `cmd/pertica/rename_windows.go`; `TestWriteAtomicConcurrentWriters` in
  `cmd/pertica/lock_test.go`).
- **Single-write `O_APPEND` log appends**: Validate batches against the graph
  with pending events folded in, then append to `dag-events.jsonl` in place
  using `O_WRONLY|O_APPEND|O_CREATE` in one `Write` followed by `Sync`,
  prepending a newline only when the file does not end with one (`appendLog` in
  `cmd/pertica/files.go`, `appendLocked` in `cmd/pertica/ev.go`;
  `TestEvAppendsInPlace` in `cmd/pertica/lock_test.go`,
  `TestEvAppendsInReferenceForm` and `TestEvRefusedAppendsNothing` in
  `cmd/pertica/ev_test.go`).
- **Cross-process file lock via `github.com/gofrs/flock`**: Serialize access on
  `dag-events.jsonl.lock` using `github.com/gofrs/flock` (`v0.13.2` in
  `go.mod`, BSD-3-Clause), which takes `flock(2)` on Unix (matching `flock(1)`
  and Python's `fcntl.flock`) and first-byte `LockFileEx` on Windows
  (`lockFolder` and `withLock` in `cmd/pertica/lock.go`). Writers (`pertica ev`,
  `pertica forge --apply`, `pertica ledger --apply`, `pertica run`, and
  `pertica snapshot`) create the lock file when absent and poll every 50 ms up
  to `lockTimeout` (300 s); on timeout they return `errLocked`
  (`"lock held by another writer"`, kept so the controller's planning scripts
  detect self-locking) and write nothing (`TestConcurrentWritersAllLand`,
  `TestHeldLockMakesEvWaitAndFail`, `TestFlockInterop`, `TestLockMarkInError`,
  `TestFreeLockTakenAtOnce`, and `TestOuterHolderReleasedMidWait` in
  `cmd/pertica/lock_test.go`). Lock-aware readers (`pertica status --json` in
  `cmd/pertica/status.go` and `pertica archive verify` in
  `cmd/pertica/snapshot.go`) take the lock only when `dag-events.jsonl.lock`
  exists and never create it (`TestStatusBoundaries` in
  `cmd/pertica/status_test.go`).
- **Pinned folded prefix**: Record `applied`, `applied_bytes`, and
  `applied_sha256` in `dag-status.json` (`statusFile` and `checkPrefix` in
  `cmd/pertica/folder.go`); refuse `run`, `ev`, and `status --json` if the
  folded prefix shrank or changed hash (`TestChangedPrefixIsRefused` in
  `cmd/pertica/lock_test.go`).
- **Alternatives rejected or not taken**: Hand-written per-OS `flock(2)` and
  `LockFileEx` wrappers were replaced by `github.com/gofrs/flock` in PR 30
  without changing lock semantics or error text. Replacing the file store with
  a database is open research in issue 89, not decided here.

## Consequences

- **Positive**: Concurrent `pertica` processes and `flock(1)` or `fcntl.flock`
  callers serialize without losing events or breaking open reader handles, and
  refused batches or rewritten history fail closed without mutating folder
  files (`TestConcurrentWritersAllLand`, `TestFlockInterop`,
  `TestEvAppendsInPlace`, and `TestChangedPrefixIsRefused` in
  `cmd/pertica/lock_test.go`; `TestRunMismatchLeavesFilesUnwritten` and
  `TestRunRefusedEventLeavesFilesUnwritten` in `cmd/pertica/main_test.go`).
- **Positive**: `cmd/pertica` carries one direct dependency
  (`github.com/gofrs/flock` in `go.mod`), while the root `pertica` library
  remains standard-library-only.
- **Negative**: Whole-file reads impose hard size ceilings (`maxEventsBytes` =
  256 MiB, `maxDagBytes` = 256 MiB, and `maxStatusBytes` = 64 MiB in
  `cmd/pertica/files.go`; `maxEvents` = 4,194,304 events in
  `cmd/pertica/folder.go`), bounding the live log
  (`TestSnapshotMaxEventsBytesBound` in `cmd/pertica/snapshot_test.go`). PR 79
  added folded-prefix archiving into `dag-events.archive` via
  `pertica snapshot`, `pertica archive verify`, and auto-rotation in
  `pertica run` above `defaultSnapshotAt` (128 MiB) (`cmd/pertica/files.go`,
  `cmd/pertica/run.go`, `cmd/pertica/snapshot.go`; `TestSnapshotEquivalence`,
  `TestSnapshotConcatenationEqualsOriginalLog`,
  `TestArchiveVerifyTamperedSegment`, `TestSnapshotInterruptedRotation`, and
  `TestSnapshotAutoTriggerOnRun` in `cmd/pertica/snapshot_test.go`), while
  unfolded backlogs still cannot exceed 256 MiB and broader snapshot design in
  issue 78 remains an open constraint rather than a closed decision.
- **Negative**: All writers contend on one folder-wide lock with up to a 300 s
  wait (`cmd/pertica/lock.go`), and unlocked graph readers (`pertica frontier`,
  `pertica waiting`, `pertica slack`, `pertica publish`) rely on `writeAtomic`
  rename atomicity (`cmd/pertica/files.go`).
