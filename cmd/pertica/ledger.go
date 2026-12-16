// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/plurano/pertica"
)

// `pertica ledger` moves the graph when the controller verifies work: an
// answer <base>-verified in answer-ledger.json, whose base id a node lists in
// its answers ref list, proposes that node done-partial; the node goes done
// once every answer id it lists has its -verified answer. A node whose forge
// items close goes done through `pertica forge`, which reads the forge; this
// command reads none. Done never moves back, and parked and roll-up nodes are
// never moved. A verified answer that no node links is reported as queued.
// A coverage-closer or no-work -verified answer is no evidence of done work,
// and a done proposal whose dependencies are open is reported as deps_open,
// never as an event --apply would refuse.

// ledgerName is the controller's answer ledger in the planning folder.
const ledgerName = "answer-ledger.json"

// maxLedgerBytes bounds the ledger file read.
const maxLedgerBytes = 64 << 20

// verifiedSuffix marks the answer that verifies the answer of its base id.
const verifiedSuffix = "-verified"

// closerRow marks a -verified answer whose leading clause names a coverage
// closer, or whose text right after that clause is a no-work: marker; a word
// in the prose after the clause can describe completed work. The clause comes
// in several real shapes (an optional controller time, "closer from" or
// "closer for", extra text, a clause that ends the answer); on 2026-12-16 this
// rule matched the same 5518 closer rows of the answer ledger as the earlier
// word match, and no other row.
var closerRow = regexp.MustCompile(`(?i)^verified \([^()\r\n]*\bcoverage closer\b[^()\r\n]*\)|^verified \([^()\r\n]*\): no-work:`)

// rollUpID are the ids of the roll-up nodes (RP, RD, FC and GAP with a number);
// a roll-up counts forge items without a milestone and never takes an answer.
var rollUpID = regexp.MustCompile(`^(?:RP|RD|FC|GAP)\d+$`)

// rollUpSource is the source prefix of a roll-up node.
const rollUpSource = "forge-no-milestone:"

// ledgerResult is one ledger run: the proposed events and what the run counted.
type ledgerResult struct {
	Events  []string `json:"-"`
	Done    int      `json:"proposed_done"`
	Partial int      `json:"proposed_done_partial"`
	Kept    int      `json:"partial_kept"`
	Already int      `json:"already_done"`
	Parked  int      `json:"parked_skipped"`
	RollUps int      `json:"rollups_skipped"`
	Queued  []string `json:"queued"`
	// DepsOpen names each node a done proposal skipped for open dependencies.
	DepsOpen []string `json:"deps_open"`
}

// ledgerBatch tracks verified answers, linked bases and nodes proposed finished
// so far in file order. Both done and done-partial satisfy dependencies.
type ledgerBatch struct {
	verified map[string]bool
	linked   map[string]bool
	proposed map[string]bool
}

// ledgerFolder computes the events for a folder, against the graph with the
// pending events of the log folded in, so a rerun after --apply proposes nothing.
func ledgerFolder(ctx context.Context, dir string) (ledgerResult, error) {
	f, err := loadFolder(ctx, dir)
	if err != nil {
		return ledgerResult{}, err
	}
	verified, err := readLedger(ctx, f)
	if err != nil {
		return ledgerResult{}, err
	}
	g, err := pendingGraph(f)
	if err != nil {
		return ledgerResult{}, err
	}
	pending, err := f.fresh()
	if err != nil {
		return ledgerResult{}, err
	}
	var res ledgerResult
	batch := ledgerBatch{verified: verified, linked: map[string]bool{}, proposed: map[string]bool{}}
	for _, id := range f.order(pending) {
		if n, ok := g.Node(id); ok {
			before := len(res.Events)
			res.propose(g, n, batch)
			if len(res.Events) > before {
				batch.proposed[id] = true
			}
		}
	}
	res.Queued = queued(verified, batch.linked)
	return res, ctx.Err()
}

func readLedger(ctx context.Context, f *folder) (map[string]bool, error) {
	data, err := readBounded(ctx, f.path(ledgerName), maxLedgerBytes)
	if err != nil {
		return nil, err
	}
	verified, err := ledgerIDs(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ledgerName, err)
	}
	return verified, nil
}

// queued are the verified answers whose base id no node lists, in natural order.
func queued(verified, linked map[string]bool) []string {
	out := []string{}
	for id := range verified {
		if base, ok := strings.CutSuffix(id, verifiedSuffix); ok && base != "" && !linked[base] {
			out = append(out, id)
		}
	}
	slices.SortFunc(out, pertica.NaturalOrder)
	return out
}

// propose adds the event a node's verified answers call for, and marks the
// answers it links; a done proposal with open dependencies is named in
// DepsOpen instead.
func (res *ledgerResult) propose(g *pertica.Graph, n pertica.Node, batch ledgerBatch) {
	answers := answerIDs(n.Fields["answers"])
	var have []string
	for _, base := range answers {
		batch.linked[base] = true
		if batch.verified[base+verifiedSuffix] {
			have = append(have, base+verifiedSuffix)
		}
	}
	switch {
	case len(have) == 0:
		return
	case n.State == pertica.StateDone || n.State.Closed():
		res.Already++
		return
	case n.Fields["parked"] == true:
		res.Parked++
		return
	case rollUp(n.ID, n.Fields):
		res.RollUps++
		return
	}
	ev := "ledger " + strings.Join(have, ", ")
	switch {
	case len(have) == len(answers):
		res.proposeDone(n.ID, ev, openDeps(g, n, batch.proposed))
	case n.State == pertica.StateDonePartial:
		res.Kept++
	default:
		res.Events = append(res.Events, proposalLine("state", n.ID, "state", string(pertica.StateDonePartial), "ev", ev))
		res.Partial++
	}
}

// proposeDone records either the done event or the dependencies blocking it.
func (res *ledgerResult) proposeDone(id, ev string, open []string) {
	if len(open) > 0 {
		res.DepsOpen = append(res.DepsOpen, id+": "+strings.Join(open, ", "))
		return
	}
	res.Events = append(res.Events, proposalLine("state", id, "state", string(pertica.StateDone), "ev", ev))
	res.Done++
}

// answerIDs reads a node's answers ref list.
func answerIDs(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		ids := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				ids = append(ids, s)
			}
		}
		return ids
	}
	return nil
}

// rollUp reports whether a node is a roll-up: forge units, a forge source
// without milestone, or a roll-up id.
func rollUp(id string, fields map[string]any) bool {
	if fields["units_from_forge"] == true || rollUpID.MatchString(id) {
		return true
	}
	source, ok := fields["source"].(string)
	return ok && strings.HasPrefix(source, rollUpSource)
}

// ledgerFile is the shape of answer-ledger.json: one object with the single
// key "answers", an object keyed by answer id.
type ledgerFile struct {
	Answers map[string]json.RawMessage `json:"answers"`
}

// ledgerAnswer is one answer: the text and when it was given (ISO 8601 local
// time, no zone).
type ledgerAnswer struct {
	Answer *string `json:"answer"`
	At     *string `json:"at"`
}

// ledgerIDs reads the answer ids of a ledger in the controller's shape, each
// true when it is evidence of done work (false for a closerRow answer). Any
// other shape, a value without the texts answer and at, a blank id or
// trailing data is an error: a ledger read wrong would move nodes wrong.
func ledgerIDs(data []byte) (map[string]bool, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var file ledgerFile
	if err := dec.Decode(&file); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after the ledger")
	}
	if file.Answers == nil {
		return nil, errors.New(`no "answers" object`)
	}
	ids := make(map[string]bool, len(file.Answers))
	for id, raw := range file.Answers {
		if strings.TrimSpace(id) == "" {
			return nil, errors.New("blank answer id")
		}
		var a ledgerAnswer
		if err := json.Unmarshal(raw, &a); err != nil || a.Answer == nil || a.At == nil {
			return nil, fmt.Errorf("answer %s is not an object with the texts answer and at", id)
		}
		ids[id] = !closerRow.MatchString(*a.Answer)
	}
	return ids, nil
}

// ledgerCommand is `pertica ledger --dir D [--apply]`.
func ledgerCommand(ctx context.Context, dir string, rest []string, _ io.Reader, stdout io.Writer) error {
	if len(rest) > 0 && !slices.Equal(rest, []string{"--apply"}) {
		return fmt.Errorf("%w: ledger takes --apply", errUsage)
	}
	res, err := ledgerFolder(ctx, dir)
	if err != nil {
		return err
	}
	return writeProposals(ctx, stdout, dir, res.Events, res, len(rest) == 1)
}
