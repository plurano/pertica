// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/plurano/pertica"
)

// timeFormat is the reference's time.strftime("%Y-%m-%dT%H:%M:%S"), local time.
const timeFormat = "2006-01-02T15:04:05"

// runResult is what one run did.
type runResult struct {
	first     bool
	events    int
	evaluated int
	changes   []pertica.Change
	graph     *pertica.Graph
}

// runFolder folds the events after "applied" into the graph, re-evaluates
// sparsely, checks the result against a full pass and writes both files. A
// refused event or a mismatch leaves the files unwritten.
func runFolder(ctx context.Context, dir string, now time.Time) (out runResult, err error) {
	err = withLock(ctx, dir, true, func() error {
		out, err = runLocked(ctx, dir, now)
		return err
	})
	return out, err
}

// runLocked is runFolder for a caller that holds the folder lock. It also
// rotates the event log when autoRotate says so.
func runLocked(ctx context.Context, dir string, now time.Time) (runResult, error) {
	f, err := loadFolder(ctx, dir)
	if err != nil {
		return runResult{}, err
	}
	fresh, err := f.fresh()
	if err != nil {
		return runResult{}, err
	}
	first := len(f.status) == 0
	g, err := baseline(f, first)
	if err != nil {
		return runResult{}, fmt.Errorf("%w; graph left unwritten", err)
	}
	res, err := g.Step(eventsOf(fresh)...)
	if err != nil {
		return runResult{}, fmt.Errorf("%w; graph left unwritten", err)
	}
	if err := writeRun(ctx, f, g, fresh, now, maxDagBytes, maxStatusBytes); err != nil {
		return runResult{}, err
	}
	if f.autoRotate() {
		if _, err := snapshotLocked(ctx, dir, now); err != nil {
			return runResult{}, err
		}
	}
	out := runResult{first: first, events: len(fresh), evaluated: res.Evaluated, changes: res.Changes, graph: g}
	if first {
		out.evaluated, out.changes = g.Len(), nil
	}
	return out, nil
}

// baseline builds the graph the fresh events fold into: a full pass on the
// first run, else the stored statuses.
func baseline(f *folder, first bool) (*pertica.Graph, error) {
	if first {
		return pertica.New(f.nodes, options())
	}
	return pertica.Resume(f.nodes, f.status, options())
}

// autoRotate reports whether run archives the event log after its write: the
// log holds events and is larger than snapshotAt.
func (f *folder) autoRotate() bool {
	return int64(len(f.logBytes)) > snapshotAt && len(f.events) > 0
}

// writeRun renders the graph, when fresh events changed it, and the status, then
// writes them. A render above its limit leaves both files as they were.
func writeRun(ctx context.Context, f *folder, g *pertica.Graph, fresh []eventLine, now time.Time, dagLimit, statusLimit int64) error {
	var dag []byte
	if len(fresh) > 0 {
		var err error
		dag, err = f.renderDag(g, fresh)
		if err != nil {
			return fmt.Errorf("render %s: %w", dagName, err)
		}
	}
	status, err := f.runStatusBytes(g, fresh, now, statusLimit)
	if err != nil {
		return err
	}
	return writeRunFiles(ctx, f, dag, status, dagLimit, statusLimit)
}

// runStatusBytes renders the status with every event applied. When the log will
// rotate, it also refuses a status that exceeds limit once the segment is added.
func (f *folder) runStatusBytes(g *pertica.Graph, fresh []eventLine, now time.Time, limit int64) ([]byte, error) {
	end, hash := f.prefixOf()
	ids, snap := f.order(fresh), g.Snapshot()
	status, err := renderStatus(len(f.events), end, hash, now.Format(timeFormat), ids, snap, f.archive)
	if err != nil {
		return nil, fmt.Errorf("render %s: %w", statusName, err)
	}
	if !f.autoRotate() || int64(len(status)) > limit {
		return status, nil
	}
	// Rotation adds an archive entry. Check that status too before writing either file.
	name, err := nextSegmentName(f.archive)
	if err != nil {
		return nil, err
	}
	seg := archiveSegment{Name: name, Events: len(f.events), Bytes: end, SHA256: hash}
	if _, err := f.renderRotation(seg, now, ids, snap, limit); err != nil {
		return nil, err
	}
	return status, nil
}

// Check both renders before replacing either file. A nil dag leaves the graph untouched.
func writeRunFiles(ctx context.Context, f *folder, dag, status []byte, dagLimit, statusLimit int64) error {
	if int64(len(dag)) > dagLimit {
		return boundError(f.path(dagName), int64(len(dag)), dagLimit)
	}
	if int64(len(status)) > statusLimit {
		return boundError(f.path(statusName), int64(len(status)), statusLimit)
	}
	if dag != nil {
		if err := writeAtomic(ctx, f.path(dagName), dag); err != nil {
			return err
		}
	}
	return writeAtomic(ctx, f.path(statusName), status)
}

// report prints the run the way dag_sparse.py does, without its score column:
// the score is the plan's own and stays out of pertica.
func report(out io.Writer, r runResult) error {
	tail := "baseline"
	if !r.first {
		tail = fmt.Sprintf("%d transitions", len(r.changes))
	}
	lines := []string{fmt.Sprintf("events applied: %d; re-evaluated %d of %d nodes; %s", r.events, r.evaluated, r.graph.Len(), tail)}
	titles := make(map[string]string, len(r.changes))
	for _, c := range r.changes {
		if n, ok := r.graph.Node(c.ID); ok {
			if title, ok := n.Fields["title"].(string); ok {
				titles[c.ID] = title
			}
		}
	}
	for _, c := range r.changes {
		from := "new"
		if !c.Added {
			from = strings.TrimRight(c.From.String(), "+")
		}
		to := strings.TrimRight(c.To.String(), "+")
		lines = append(lines, fmt.Sprintf("  %s %s -> %s %s", pad(c.ID, 5), pad(from, 22), pad(to, 30), cut(titles[c.ID], 52)))
	}
	lines = append(lines, totals(r.graph.Snapshot()))
	_, err := io.WriteString(out, strings.Join(lines, "\n")+"\n")
	return err
}

// totals counts the statuses by kind, sorted by kind name.
func totals(snap map[string]pertica.Status) string {
	counts := countKinds(snap)
	kinds := make([]string, 0, len(counts))
	for kind := range counts {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		parts = append(parts, fmt.Sprintf("%s %d", kind, counts[kind]))
	}
	return "totals: " + strings.Join(parts, ", ")
}

// countKinds counts the statuses by kind name.
func countKinds(snap map[string]pertica.Status) map[string]int {
	counts := make(map[string]int)
	for _, st := range snap {
		counts[st.Kind.String()]++
	}
	return counts
}

// pad left-aligns s in width characters, as Python's format spec "<width".
func pad(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}

// cut keeps the first n characters of s, as Python's s[:n].
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
