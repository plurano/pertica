// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/plurano/pertica"
)

// maxNewEvents bounds the events one ev call appends.
const maxNewEvents = pertica.MaxEventsPerStep

// appendEvents validates events against the graph as it will be once the
// pending events are folded, then appends them to the log with a "ts" each. A
// refused event appends nothing.
func appendEvents(ctx context.Context, dir string, lines []string, now time.Time) (int, error) {
	if len(lines) == 0 || len(lines) > maxNewEvents {
		return 0, fmt.Errorf("give 1 to %d events", maxNewEvents)
	}
	f, err := loadFolder(ctx, dir)
	if err != nil {
		return 0, err
	}
	g, err := pendingGraph(f)
	if err != nil {
		return 0, err
	}
	stamp, err := encodePlain(now.Format(timeFormat))
	if err != nil {
		return 0, err
	}
	var out bytes.Buffer
	events := make([]pertica.Event, 0, len(lines))
	for i, line := range lines {
		ev, rendered, err := stampEvent([]byte(line), stamp)
		if err != nil {
			return 0, fmt.Errorf("event %d: %w", i, err)
		}
		events = append(events, ev)
		out.Write(rendered)
		out.WriteByte('\n')
	}
	if _, err := g.Step(events...); err != nil {
		return 0, err
	}
	log := joinLog(f.logBytes, out.Bytes())
	if len(log) > maxEventsBytes {
		return 0, fmt.Errorf("%s would exceed %d bytes", eventsName, maxEventsBytes)
	}
	return len(lines), writeAtomic(ctx, f.path(eventsName), log)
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

func joinLog(log, lines []byte) []byte {
	out := make([]byte, 0, len(log)+len(lines)+1)
	out = append(out, log...)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return append(out, lines...)
}
