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

// ledgerName is the controller's answer ledger in the planning folder.
const ledgerName = "answer-ledger.json"

// maxLedgerBytes bounds the ledger file read.
const maxLedgerBytes = 64 << 20

// verifiedSuffix marks the answer that verifies the answer of its base id.
const verifiedSuffix = "-verified"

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
	res, linked := ledgerResult{}, map[string]bool{}
	for _, id := range f.order(pending) {
		if n, ok := g.Node(id); ok {
			res.propose(n, verified, linked)
		}
	}
	res.Queued = queued(verified, linked)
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
// answers it links.
func (res *ledgerResult) propose(n pertica.Node, verified, linked map[string]bool) {
	answers := answerIDs(n.Fields["answers"])
	var have []string
	for _, base := range answers {
		linked[base] = true
		if verified[base+verifiedSuffix] {
			have = append(have, base+verifiedSuffix)
		}
	}
	switch {
	case len(have) == 0:
		return
	case n.State == pertica.StateDone:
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
		res.Events = append(res.Events, proposalLine("state", n.ID, "state", string(pertica.StateDone), "ev", ev))
		res.Done++
	case n.State == pertica.StateDonePartial:
		res.Kept++
	default:
		res.Events = append(res.Events, proposalLine("state", n.ID, "state", string(pertica.StateDonePartial), "ev", ev))
		res.Partial++
	}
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

// ledgerEntry is one answer of a ledger written as a list.
type ledgerEntry struct {
	ID *string `json:"id"`
}

// ledgerIDs reads the answer ids of a ledger: an object keyed by answer id, a
// list of answers each with a text "id", or that list under "answers". Any
// other shape, an entry without a text id, a blank id or trailing data is an
// error: a ledger read wrong would move nodes wrong.
func ledgerIDs(data []byte) (map[string]bool, error) {
	var top any
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&top); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after the ledger")
	}
	var ids []string
	switch x := top.(type) {
	case map[string]any:
		if list, ok := x["answers"].([]any); ok && len(x) == 1 {
			return entryIDs(list)
		}
		for id := range x {
			ids = append(ids, id)
		}
	case []any:
		return entryIDs(x)
	default:
		return nil, errors.New("not an object or a list of answers")
	}
	return idSet(ids)
}

func entryIDs(list []any) (map[string]bool, error) {
	ids := make([]string, 0, len(list))
	for i, item := range list {
		raw, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		var e ledgerEntry
		if _, isObject := item.(map[string]any); !isObject || json.Unmarshal(raw, &e) != nil || e.ID == nil {
			return nil, fmt.Errorf("answer %d has no text id", i)
		}
		ids = append(ids, *e.ID)
	}
	return idSet(ids)
}

func idSet(ids []string) (map[string]bool, error) {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return nil, errors.New("blank answer id")
		}
		set[id] = true
	}
	return set, nil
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
