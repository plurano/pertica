// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/plurano/pertica"
	"github.com/plurano/pertica/plan"
)

// maxNewEvents bounds the events one ev call appends.
const maxNewEvents = pertica.MaxEventsPerStep

// appendEvents validates events against the graph as it will be once the
// pending events are folded, then appends them to the log with a "ts" each,
// all under the folder's lock. A refused event appends nothing.
func appendEvents(ctx context.Context, dir string, lines []string, now time.Time) (int, error) {
	if len(lines) == 0 || len(lines) > maxNewEvents {
		return 0, fmt.Errorf("give 1 to %d events", maxNewEvents)
	}
	err := withLock(ctx, dir, true, func() error { return appendLocked(ctx, dir, lines, now) })
	if err != nil {
		return 0, err
	}
	return len(lines), nil
}

func appendLocked(ctx context.Context, dir string, lines []string, now time.Time) error {
	f, err := loadFolder(ctx, dir)
	if err != nil {
		return err
	}
	g, err := pendingGraph(f)
	if err != nil {
		return err
	}
	stamp, err := encodePlain(now.Format(timeFormat))
	if err != nil {
		return err
	}
	var out bytes.Buffer
	events := make([]pertica.Event, 0, len(lines))
	for i, line := range lines {
		ev, rendered, err := stampEvent([]byte(line), stamp)
		if err != nil {
			return fmt.Errorf("event %d: %w", i, err)
		}
		events = append(events, ev)
		out.Write(rendered)
		out.WriteByte('\n')
	}
	if err := stepChecked(g, events); err != nil {
		return err
	}
	if next := int64(len(f.logBytes) + out.Len() + 1); next > maxEventsBytes {
		return boundError(f.path(eventsName), next, maxEventsBytes)
	}
	needsNewline := len(f.logBytes) > 0 && f.logBytes[len(f.logBytes)-1] != '\n'
	return appendLog(ctx, f.path(eventsName), needsNewline, out.Bytes())
}

// stepChecked folds the new events one at a time, each checked against the
// graph with the events before it folded in.
func stepChecked(g *pertica.Graph, events []pertica.Event) error {
	for i, ev := range events {
		if err := entryCheck(g, ev); err != nil {
			return fmt.Errorf("event %d: %w", i, err)
		}
		if _, err := g.Step(ev); err != nil {
			return fmt.Errorf("event %d: %w", i, err)
		}
	}
	return nil
}

// entryCheck holds a new event to the rules history may break but a new event
// may not, against the graph with the earlier events folded in:
//   - set and add: no null for a scored field, a due or not_before that is a date
//     (plan.CheckEntry), and units_done within units on the merged node;
//   - state done: every dependency finished, unless the event carries
//     "override": "<reason>".
func entryCheck(g *pertica.Graph, ev pertica.Event) error {
	switch ev.Kind {
	case pertica.EventAdd:
		if ev.New != nil {
			return plan.CheckEntry(true, ev.New.Fields)
		}
	case pertica.EventSet:
		if err := plan.CheckEntry(false, ev.Fields); err != nil {
			return err
		}
		if n, ok := g.Node(ev.Node); ok {
			merged := maps.Clone(n.Fields)
			if merged == nil {
				merged = map[string]any{}
			}
			maps.Copy(merged, ev.Fields)
			return plan.CheckUnits(merged)
		}
	case pertica.EventState:
		if ev.State == pertica.StateDone {
			return depsFinished(g, ev)
		}
	}
	return nil
}

// depsFinished refuses done for a node with an unfinished dependency, unless
// the event names a reason in "override".
func depsFinished(g *pertica.Graph, ev pertica.Event) error {
	n, ok := g.Node(ev.Node)
	if !ok || strings.TrimSpace(ev.Meta["override"]) != "" {
		return nil
	}
	if open := openDeps(g, n, nil); len(open) > 0 {
		return fmt.Errorf("state done for %s while dependencies are open: %s; add \"override\": \"<reason>\" to record why", n.ID, strings.Join(open, ", "))
	}
	return nil
}

// openDeps names the dependencies of a node that are not finished, each as
// "<id> (<state>)", in the node's dependency order. A dry run can supply
// dependencies finished by earlier proposals that are not yet in the graph.
func openDeps(g *pertica.Graph, n pertica.Node, proposed map[string]bool) []string {
	var open []string
	for _, dep := range n.Deps {
		if proposed[dep] {
			continue
		}
		if d, ok := g.Node(dep); ok && !d.State.Finished() {
			open = append(open, fmt.Sprintf("%s (%s)", dep, d.State))
		}
	}
	return open
}

// pendingGraph is the graph with every event of the log folded in.
func pendingGraph(f *folder) (*pertica.Graph, error) {
	pending, err := f.fresh()
	if err != nil {
		return nil, err
	}
	g, err := pertica.New(f.nodes, options())
	if err != nil {
		return nil, err
	}
	if _, err := g.Step(eventsOf(pending)...); err != nil {
		return nil, fmt.Errorf("pending events of %s no longer apply: %w", eventsName, err)
	}
	return g, nil
}

// stampEvent parses one event and renders its log line: the event's own key
// order, "ts" added when absent, spaced as Python's json.dumps writes it.
func stampEvent(raw []byte, stamp []byte) (pertica.Event, []byte, error) {
	ev, err := pertica.ParseEvent(raw)
	if err != nil {
		return pertica.Event{}, nil, err
	}
	obj, err := parseObject(raw)
	if err != nil {
		return pertica.Event{}, nil, err
	}
	if _, ok := obj.vals["ts"]; !ok {
		obj.set("ts", stamp)
	}
	var buf bytes.Buffer
	if err := obj.compact(&buf); err != nil {
		return pertica.Event{}, nil, err
	}
	return ev, pySeparators(buf.Bytes()), nil
}
