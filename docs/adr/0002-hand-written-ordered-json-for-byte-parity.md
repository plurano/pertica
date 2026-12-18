<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# ADR-0002: Hand-written ordered JSON for byte parity

- **Status**: Accepted
- **Date**: 2026-12-18
- **Authors**: Lusoris

## Context

`pertica` (Latin *pertica*, pronounced `PER-ti-ka`, the measuring rod of Roman
land surveyors) replaces the Python reference evaluator on live planning
folders (`program-dag.json`, `dag-events.jsonl`, `dag-status.json`) shared with
the controller's planning scripts. If folding a small event batch reordered
object keys, changed spacing or Unicode escapes, or rewrote untouched numbers
such as `1.0` as `1`, every run would produce noisy diffs across hundreds of
nodes and break byte-for-byte parity checks against reference fixtures.

Go's standard `encoding/json` marshals maps with sorted keys, escapes `<`, `>`,
and `&` by default, writes raw UTF-8 where Python's `json.dumps` emits
`\uXXXX` escapes (and UTF-16 surrogate pairs above `U+FFFF`), normalizes
numeric text on round-trip, and uses compact `,` and `:` separators instead of
`", "` and `": "` on event lines. In the Go 1.27 toolchain that `go.mod`
pins, `encoding/json/jsontext` and `encoding/json/v2` still build only under
`//go:build goexperiment.jsonv2` (`src/encoding/json/v2` in the Go source).
Repeated `encoding/json` tokenization previously dominated `pertica run`
latency and allocations (`README.md`).

## Decision

Implement a hand-written ordered JSON and fast-decode layer on top of Go's
standard `encoding/json` across `json.go`, `fastjson.go`,
`cmd/pertica/ordered.go`, `cmd/pertica/hints.go`, `cmd/pertica/folder.go`, and
`cmd/pertica/ev.go`, adding no external JSON dependencies (`go.mod`):

- **Strict library codec and fast paths (`json.go`, `fastjson.go`)**:
  `ParseEvent`, `Node.UnmarshalJSON`, `NodeFromFields`, `Node.MarshalJSON`, and
  `Node.Object` flatten free-form node fields beside reserved keys, reject
  unknown event keys and trailing tokens (`decodeStrict`), and convert numbers
  at every depth to `int64` when whole and `float64` otherwise within
  `maxValueNodes` (`1 << 16`) containers (`normalizeNumbers` in `json.go`;
  `TestParseEventKinds`, `TestParseEventAdd`, `TestParseEventRefuses`,
  `TestNodeJSONRoundTrip`, `TestNodeJSONEdges`, `TestSnapshotJSON`,
  `TestParseStatus`, and `TestNormalizeNumbersBound` in `json_test.go`;
  `TestReferenceTransitions`, `TestReferenceRefusals`, and `TestReferenceRefs`
  in `reference_test.go`). `fastText`, `fastScalar`, `fastNumber`,
  `fastTextList`, and `fastValue` in `fastjson.go` decode unescaped strings,
  strict JSON numbers, booleans, `null`, and plain string lists without a
  `json.Decoder`, delegating everything else to `decodeStrict` and
  `decodeValue` (`TestFastValueMatchesTheDecoder` and
  `TestFastValueMatchesTheDecoderOnRandomValues` in `fastjson_test.go`).
- **Order- and byte-preserving folder reader and writer
  (`cmd/pertica/ordered.go`, `cmd/pertica/hints.go`, `cmd/pertica/folder.go`)**:
  `parseObject` and single-pass `parseDag` read JSON objects into `object`
  (ordered `keys` plus raw `vals`), refusing duplicate keys, trailing data, and
  containers over `maxObjectKeys` (`1 << 20`) (`TestParseObject` and
  `TestParseDag` in `cmd/pertica/ordered_test.go`). `renderDag` and
  `renderNode` (`cmd/pertica/folder.go`) combine each node's origin `object`
  with fresh values via `merge` and `keepIfSame` (`cmd/pertica/ordered.go`) and
  event-order `keyHints` (`cmd/pertica/hints.go`): surviving keys keep their
  order, unchanged values keep their exact bytes, newly added keys follow event
  order, and remaining keys follow sorted order (`TestMergeKeepsOrderAndBytes`
  in `cmd/pertica/ordered_test.go`).
- **Reference wire formatting and history compatibility**: `valueEncoder` and
  `encodePlain` disable HTML escaping (`SetEscapeHTML(false)`) with `plainJSON`
  fast paths (`TestEncoderFastPathsMatchTheEncoder` and
  `TestWriteCompactMatchesJSONCompact` in `cmd/pertica/ordered_test.go`);
  `indented` formats `program-dag.json` with 1-space indent and
  `dag-status.json` with 0-space indent before applying `asciiEscape`
  (`cmd/pertica/folder.go`, `TestAsciiEscape` in `cmd/pertica/ordered_test.go`);
  `stampEvent` spaces `dag-events.jsonl` lines with `pySeparators`
  (`cmd/pertica/ev.go`, `TestPySeparators` in `cmd/pertica/ordered_test.go`,
  `TestEvAppendsInReferenceForm` in `cmd/pertica/ev_test.go`). Legacy log
  shapes (`historyIgnored` ignoring `"node"` on logged `need-` events in
  `parseHistoryEvent`, plus empty ref lists on nodes) stay readable while `ev`
  refuses them in new events (`cmd/pertica/folder.go`;
  `TestHistoryShapesReachTheCleanResult`, `TestHistoryNeedCloseIgnoresNode`,
  `TestHistoryAllowListIsNarrow`, and `TestEvRefusesNeedCloseWithNode` in
  `cmd/pertica/history_test.go`).
- **Byte-parity fixtures and revisit trigger**: Lock byte-for-byte parity
  against `cmd/pertica/testdata/parity` and `cmd/pertica/testdata/realshape`
  (`TestParityWithReference` and `TestRealShapeByteIdentity` in
  `cmd/pertica/main_test.go`; `REUSE.toml` annotates `cmd/pertica/testdata`
  externally because parity tests compare those JSON files byte for byte).
  Revisit trigger: issue 74 tracks rebuilding this layer on
  `encoding/json/jsontext` once `encoding/json/v2` reaches general availability
  in Go, subject to preserving fixture byte parity.

## Consequences

- **Positive**: `pertica run` and `pertica ev` match the Python reference
  evaluator's JSON outputs byte for byte across `cmd/pertica/testdata/parity`
  and the 605-node `cmd/pertica/testdata/realshape` fixture
  (`TestParityWithReference` and `TestRealShapeByteIdentity` in
  `cmd/pertica/main_test.go`), keeping diffs minimal and the root package's
  imports to the standard library (`go list -deps .`).
- **Positive**: Single-pass `parseDag` loading and decoder-free scalar and
  string-list fast paths cut `program-dag.json` parse and render allocations
  (`README.md`) while differential and random tests hold them equal to
  `encoding/json` (`TestFastValueMatchesTheDecoderOnRandomValues` in
  `fastjson_test.go`, `TestEncoderFastPathsMatchTheEncoder` in
  `cmd/pertica/ordered_test.go`).
- **Negative**: Roughly a thousand lines of custom JSON scanning, number
  grammar validation, key-order merging, and ASCII/separator formatting
  (`json.go`, `fastjson.go`, `cmd/pertica/ordered.go`, `cmd/pertica/hints.go`)
  must be maintained in-tree until issue 74 can replace them on generally
  available `encoding/json/jsontext` and `encoding/json/v2`.
- **Negative**: Documented intentional differences from the Python reference
  remain (`README.md`): LF line endings on Windows, sorted `deps` on added
  nodes and sorted `ref` sets, unexpanded `\uXXXX` escapes in raw `ev` inputs,
  and omission of the reference's duplicate-title guard.
