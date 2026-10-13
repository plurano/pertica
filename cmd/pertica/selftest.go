// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/plurano/pertica"
)

// selfTester runs the reference self-test of dag_sparse.py through the files of
// a temporary planning folder: every step appends events with ev and folds
// them with run, as the controller does.
type selfTester struct {
	ctx context.Context
	dir string
	now time.Time
}

func selftest(ctx context.Context, out io.Writer) (err error) {
	dir, err := os.MkdirTemp("", "pertica-selftest-")
	if err != nil {
		return fmt.Errorf("selftest: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	t := &selfTester{ctx: ctx, dir: dir, now: time.Now()}
	steps := []func() error{t.writeGraph, t.transitions, t.needsAndEdges, t.refusals, t.refs, t.refRefusals, t.random, t.corrupted}
	for _, step := range steps {
		if err := step(); err != nil {
			return fmt.Errorf("selftest: %w", err)
		}
	}
	_, err = fmt.Fprintln(out, "selftest ok: transitions, needs, edges, 12 refusals, refs in seven lists with drop, "+
		"200 random events sparse == full, corrupted snapshot caught")
	return err
}

func refNode(id string, deps ...string) map[string]any {
	return map[string]any{"id": id, "group": "g", "kind": "implementation", "state": "idea", "title": id, "next": "",
		"deps": append([]string{}, deps...), "gain": 3, "effort": 2}
}

func (t *selfTester) writeGraph() error {
	nodes := []map[string]any{refNode("A"), refNode("B", "A"), refNode("C", "B"), refNode("D", "A"), refNode("E")}
	data, err := json.Marshal(map[string]any{"id": "t", "title": "t", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		return err
	}
	return writeAtomic(t.ctx, t.dir+string(os.PathSeparator)+dagName, data)
}

func (t *selfTester) ev(lines ...string) error {
	_, err := appendEvents(t.ctx, t.dir, lines, t.now)
	return err
}

func (t *selfTester) run() (runResult, error) { return runFolder(t.ctx, t.dir, t.now) }

// step appends events and runs, returning the run.
func (t *selfTester) step(lines ...string) (runResult, error) {
	if err := t.ev(lines...); err != nil {
		return runResult{}, err
	}
	return t.run()
}

func statusOf(r runResult, id string) string {
	st, _ := r.graph.Status(id)
	return st.String()
}

func movesOf(r runResult) []string {
	ids := make([]string, 0, len(r.changes))
	for _, c := range r.changes {
		ids = append(ids, c.ID)
	}
	return ids
}

func (t *selfTester) transitions() error {
	r, err := t.run()
	if err != nil {
		return err
	}
	if statusOf(r, "A") != "ready" || !strings.HasPrefix(statusOf(r, "B"), "blocked:A") {
		return fmt.Errorf("baseline: A %q, B %q", statusOf(r, "A"), statusOf(r, "B"))
	}
	if r, err = t.step(`{"k":"state","node":"A","state":"done","ev":"t"}`); err != nil {
		return err
	}
	if statusOf(r, "B") != "ready" || !strings.HasPrefix(statusOf(r, "C"), "blocked:B") ||
		!slices.Equal(movesOf(r), []string{"A", "B", "D"}) {
		return fmt.Errorf("after A done: B %q, C %q, moves %v", statusOf(r, "B"), statusOf(r, "C"), movesOf(r))
	}
	if r.evaluated >= r.graph.Len() {
		return errors.New("sparse pass evaluated every node")
	}
	return nil
}

func (t *selfTester) needsAndEdges() error {
	r, err := t.step(`{"k":"need+","node":"B","need":"decision:x","text":"pick"}`)
	if err != nil || statusOf(r, "B") != "waiting:decision:x" {
		return fmt.Errorf("need+: B %q, %w", statusOf(r, "B"), err)
	}
	r, err = t.step(`{"k":"need-","need":"decision:x","ev":"answered"}`)
	if err != nil || statusOf(r, "B") != "ready" || !slices.Equal(movesOf(r), []string{"B"}) {
		return fmt.Errorf("need-: B %q, moves %v, %w", statusOf(r, "B"), movesOf(r), err)
	}
	r, err = t.step(`{"k":"state","node":"E","state":"in progress"}`, `{"k":"edge","node":"E","add":["C"]}`)
	if err != nil || statusOf(r, "E") != "active ahead:C" {
		return fmt.Errorf("edge: E %q, %w", statusOf(r, "E"), err)
	}
	return nil
}

// refuse checks that ev refuses an event and appends nothing.
func (t *selfTester) refuse(what, line string) error {
	before, _, err := readOptional(t.ctx, t.dir+string(os.PathSeparator)+eventsName, maxEventsBytes)
	if err != nil {
		return err
	}
	if t.ev(line) == nil {
		return fmt.Errorf("%s was accepted", what)
	}
	after, _, err := readOptional(t.ctx, t.dir+string(os.PathSeparator)+eventsName, maxEventsBytes)
	if err != nil || string(before) != string(after) {
		return fmt.Errorf("%s: refused event changed the log (read: %w)", what, err)
	}
	return nil
}

func (t *selfTester) refusals() error {
	cases := [][2]string{
		{"event for an unknown node", `{"k":"state","node":"ZZ","state":"done"}`},
		{"edge that closes a cycle", `{"k":"edge","node":"A","add":["C"]}`},
		{"unknown state", `{"k":"state","node":"A","state":"finished"}`},
		{"units_done above units", `{"k":"set","node":"E","fields":{"units":3,"units_done":4}}`},
		{"need with an unknown kind", `{"k":"need+","node":"A","need":"maybe:x"}`},
		{"recurrence outside its scale", `{"k":"set","node":"A","fields":{"recurs":3}}`},
		{"gain outside its scale", `{"k":"add","node":{"id":"Z1","group":"g","kind":"implementation","state":"idea","title":"z","next":"","deps":[],"gain":9,"effort":2}}`},
		{"negative consumer count", `{"k":"set","node":"A","fields":{"consumers":-1}}`},
	}
	for _, c := range cases {
		if err := t.refuse(c[0], c[1]); err != nil {
			return err
		}
	}
	return t.ev(`{"k":"set","node":"E","fields":{"units":3,"units_done":2}}`)
}

// refList reads one ref list of node A from the written graph.
func (t *selfTester) refList(name string) ([]string, error) {
	f, err := loadFolder(t.ctx, t.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, item := range anyList(f.nodes[0].Fields[name]) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

func anyList(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	return nil
}

func (t *selfTester) refs() error {
	cases := []struct {
		lines []string
		list  string
		want  []string
	}{
		{[]string{`{"k":"ref","node":"A","answers":["x-2","x-1"],"by":"t"}`, `{"k":"ref","node":"A","answers":["x-1"]}`}, "answers", []string{"x-1", "x-2"}},
		{[]string{`{"k":"ref","node":"A","reports":["r-1"],"research":["rr-x.md"]}`}, "reports", []string{"r-1"}},
		{[]string{`{"k":"ref","node":"A","drop":{"answers":["x-1"],"reports":["r-1"]}}`}, "answers", []string{"x-2"}},
		{nil, "reports", nil},
		{[]string{`{"k":"ref","node":"A","forge":["o/r#2","o/r#1"]}`, `{"k":"ref","node":"A","drop":{"forge":["o/r#2"]}}`}, "forge", []string{"o/r#1"}},
		{[]string{`{"k":"ref","node":"A","tasks":["task:0123456789ab"]}`}, "tasks", []string{"task:0123456789ab"}},
	}
	for i, c := range cases {
		if c.lines != nil {
			if _, err := t.step(c.lines...); err != nil {
				return fmt.Errorf("refs %d: %w", i, err)
			}
		}
		got, err := t.refList(c.list)
		if err != nil || !slices.Equal(got, c.want) {
			return fmt.Errorf("refs %d: %s = %v, want %v (read: %w)", i, c.list, got, c.want, err)
		}
	}
	return nil
}

func (t *selfTester) refRefusals() error {
	cases := [][2]string{
		{"ref drop with an unknown list", `{"k":"ref","node":"A","drop":{"files":["x"]}}`},
		{"ref with no answers", `{"k":"ref","node":"A","answers":[]}`},
		{"ref with an unknown list", `{"k":"ref","node":"A","files":["x"]}`},
		{"ref for an unknown node", `{"k":"ref","node":"ZZ","answers":["x-1"]}`},
	}
	for _, c := range cases {
		if err := t.refuse(c[0], c[1]); err != nil {
			return err
		}
	}
	return nil
}

// random appends 200 random events, one run each; a run refuses when the
// sparse result differs from the full pass.
func (t *selfTester) random() error {
	rng := &sequence{state: 7}
	for step := range 200 {
		f, err := loadFolder(t.ctx, t.dir)
		if err != nil {
			return err
		}
		line, err := randomEvent(rng, f.nodes, step)
		if err != nil {
			return err
		}
		if _, err := t.step(line); err != nil {
			return fmt.Errorf("random event %d %s: %w", step, line, err)
		}
	}
	return nil
}

func randomEvent(rng *sequence, nodes []pertica.Node, step int) (string, error) {
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	slices.Sort(ids)
	pick := ids[rng.IntN(len(ids))]
	need := "operator:" + string("abc"[rng.IntN(3)])
	states := []string{"done", "done-partial", "idea", "in progress", "planned"}
	var ev map[string]any
	switch rng.IntN(4) {
	case 0:
		ev = map[string]any{"k": "state", "node": pick, "state": states[rng.IntN(len(states))]}
		if ev["state"] == "done" {
			// Random histories close nodes with open dependencies on purpose.
			ev["override"] = "selftest: random history"
		}
	case 1:
		ev = map[string]any{"k": "need+", "node": pick, "need": need}
	case 2:
		ev = map[string]any{"k": "need-", "need": need}
	default:
		perm := rng.Perm(len(ids))
		deps := []string{ids[perm[0]], ids[perm[min(1, len(ids)-1)]]}
		node := refNode(fmt.Sprintf("N%d", step), slices.Compact(deps)...)
		node["gain"] = 2
		ev = map[string]any{"k": "add", "node": node}
	}
	data, err := json.Marshal(ev)
	return string(data), err
}

// corrupted plants a wrong status in the stored snapshot: the next run must
// refuse instead of trusting it.
func (t *selfTester) corrupted() error {
	path := t.dir + string(os.PathSeparator) + statusName
	data, err := readBounded(t.ctx, path, maxStatusBytes)
	if err != nil {
		return err
	}
	var snap statusFile
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	ids := make([]string, 0, len(snap.Status))
	for id := range snap.Status {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	victim := ids[0]
	if snap.Status[victim].Kind == pertica.Ready {
		snap.Status[victim] = pertica.Status{Kind: pertica.Done, Finished: true}
	} else {
		snap.Status[victim] = pertica.Status{Kind: pertica.Ready}
	}
	if data, err = json.Marshal(snap); err != nil {
		return err
	}
	if err := writeAtomic(t.ctx, path, data); err != nil {
		return err
	}
	if err := t.ev(`{"k":"set","node":"E","fields":{"next":"x"}}`); err != nil {
		return err
	}
	if _, err := t.run(); !errors.Is(err, pertica.ErrMismatch) {
		return fmt.Errorf("corrupted snapshot: run returned %w", err)
	}
	return nil
}

// sequence is a fixed, seeded number sequence (splitmix64) for the selftest's
// random events: reproducible run to run, and never used where security matters,
// which is why it is not math/rand (gosec G404 flags every use of it).
type sequence struct{ state uint64 }

func (s *sequence) next() uint64 {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// IntN is a number in [0, n); n is small here, so the modulo bias does not matter.
func (s *sequence) IntN(n int) int {
	if n <= 0 {
		return 0
	}
	r := s.next() % uint64(n)
	if r > math.MaxInt { // never: r < n, which is an int; the check states the bound for the conversion
		return 0
	}
	return int(r)
}

// Perm is a shuffled 0..n-1 (Fisher-Yates).
func (s *sequence) Perm(n int) []int {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	for i := n - 1; i > 0; i-- {
		j := s.IntN(i + 1)
		p[i], p[j] = p[j], p[i]
	}
	return p
}
