// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"fmt"

	"github.com/plurano/pertica"
)

// keyHints lists, per node, the keys the fresh events introduce, in event
// order: the order Python's dict gives the keys a run adds to a node.
func keyHints(fresh []eventLine, g *pertica.Graph) (map[string][]string, error) {
	closers := closedBy(g)
	hints := make(map[string][]string)
	for _, line := range fresh {
		if line.ev.Kind == pertica.EventNeedClose {
			for _, id := range closers[line.ev.Need] {
				hints[id] = append(hints[id], "needs_closed")
			}
			continue
		}
		keys, err := introduced(line)
		if err != nil {
			return nil, err
		}
		hints[line.ev.Node] = append(hints[line.ev.Node], keys...)
	}
	return hints, nil
}

// introduced lists the keys one event may add to its node.
func introduced(line eventLine) ([]string, error) {
	ev := line.ev
	switch ev.Kind {
	case pertica.EventState:
		if ev.Evidence != "" {
			return []string{"evidence"}, nil
		}
	case pertica.EventNeedOpen:
		return []string{"needs"}, nil
	case pertica.EventNote:
		return []string{pertica.NoteField}, nil
	case pertica.EventSet:
		return fieldOrder(line.raw)
	case pertica.EventRef:
		var keys []string
		for _, name := range pertica.DefaultRefLists {
			if _, ok := ev.AddRefs[name]; ok {
				keys = append(keys, name)
			}
		}
		return keys, nil
	}
	return nil, nil
}

// fieldOrder returns the keys of a set event's fields in the order written.
func fieldOrder(raw []byte) ([]string, error) {
	event, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	fields, err := parseObject(event.vals["fields"])
	if err != nil {
		return nil, fmt.Errorf("set fields: %w", err)
	}
	return fields.keys, nil
}

// closedBy maps each closed need to the nodes that carry it among their closed needs.
func closedBy(g *pertica.Graph) map[string][]string {
	out := make(map[string][]string)
	for _, n := range g.Nodes() {
		for _, c := range n.NeedsClosed {
			out[c.Need] = append(out[c.Need], n.ID)
		}
	}
	return out
}
