// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// The JSON forms follow the reference evaluator's files: a node is one object
// with its fields flattened beside id, state and deps (program-dag.json); an
// event is one object per line keyed by "k" (dag-events.jsonl); a snapshot maps
// IDs to the status text form (dag-status.json). JSON numbers become int64 when
// they are whole, float64 otherwise, at every depth.

// maxValueNodes bounds the containers one decoded JSON value may hold.
const maxValueNodes = 1 << 16

// metaKeys are provenance keys an event may carry; the graph does not read them.
var metaKeys = []string{"ts", "by", "similar_ok", "override"}

// eventKeys are the keys each event kind may carry besides "k" and the meta keys.
// A ref event also takes one key per ref list.
var eventKeys = map[EventKind][]string{
	EventState:     {"node", "state", "ev", "successor"},
	EventNeedOpen:  {"node", "need", "text"},
	EventNeedClose: {"need", "ev"},
	EventAdd:       {"node"},
	EventEdge:      {"node", "add", "drop"},
	EventSet:       {"node", "fields"},
	EventNote:      {"node", "text"},
	EventRef:       {"node", "drop"},
}

var eventDecoders = map[string]func(*Event, json.RawMessage) error{
	"node": func(e *Event, v json.RawMessage) error {
		if e.Kind != EventAdd {
			return decodeStrict(v, &e.Node)
		}
		e.New = new(Node)
		return e.New.UnmarshalJSON(v)
	},
	"state":     func(e *Event, v json.RawMessage) error { return decodeStrict(v, (*string)(&e.State)) },
	"successor": func(e *Event, v json.RawMessage) error { return decodeStrict(v, &e.Successor) },
	"need":      func(e *Event, v json.RawMessage) error { return decodeStrict(v, &e.Need) },
	"text":      func(e *Event, v json.RawMessage) error { return decodeStrict(v, &e.Text) },
	"ev":        func(e *Event, v json.RawMessage) error { return decodeStrict(v, &e.Evidence) },
	"add":       func(e *Event, v json.RawMessage) error { return decodeStrict(v, &e.AddDeps) },
	"fields":    func(e *Event, v json.RawMessage) error { return decodeFields(v, &e.Fields) },
	"drop": func(e *Event, v json.RawMessage) error {
		if e.Kind == EventEdge {
			return decodeStrict(v, &e.DropDeps)
		}
		return decodeStrict(v, &e.DropRefs)
	},
}

// ParseEvent reads one event in the reference evaluator's JSON form, for
// example {"k":"state","node":"A","state":"done","ev":"merged"}. A key the kind
// does not take is refused. ParseEvent checks the shape only; [Graph.Step]
// checks the event against the graph.
func ParseEvent(data []byte) (Event, error) {
	raw, err := decodeObject(data)
	if err != nil {
		return Event{}, fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}
	var ev Event
	if err := decodeStrict(raw["k"], (*string)(&ev.Kind)); err != nil {
		return Event{}, fmt.Errorf("%w: key \"k\": %w", ErrInvalidEvent, err)
	}
	allowed, ok := eventKeys[ev.Kind]
	if !ok {
		return Event{}, fmt.Errorf("%w: unknown event kind %q", ErrInvalidEvent, ev.Kind)
	}
	for _, key := range sortedKeys(raw) {
		if key == "k" {
			continue
		}
		if err := ev.decodeKey(key, raw[key], allowed); err != nil {
			return Event{}, fmt.Errorf("%w: %s: key %q: %w", ErrInvalidEvent, ev.Kind, key, err)
		}
	}
	return ev, nil
}

func (ev *Event) decodeKey(key string, value json.RawMessage, allowed []string) error {
	switch {
	case slices.Contains(metaKeys, key):
		if ev.Meta == nil {
			ev.Meta = make(map[string]string, 1)
		}
		var text string
		err := decodeStrict(value, &text)
		ev.Meta[key] = text
		return err
	case slices.Contains(allowed, key):
		return eventDecoders[key](ev, value)
	case ev.Kind == EventRef:
		if ev.AddRefs == nil {
			ev.AddRefs = make(map[string][]string, 1)
		}
		var ids []string
		err := decodeStrict(value, &ids)
		ev.AddRefs[key] = ids
		return err
	}
	return errors.New("not a key of this event kind")
}

var nodeDecoders = map[string]func(*Node, json.RawMessage) error{
	"id":           func(n *Node, v json.RawMessage) error { return decodeText(v, &n.ID) },
	"state":        func(n *Node, v json.RawMessage) error { return decodeText(v, (*string)(&n.State)) },
	"successor":    func(n *Node, v json.RawMessage) error { return decodeText(v, &n.Successor) },
	"deps":         func(n *Node, v json.RawMessage) error { return decodeTextList(v, &n.Deps) },
	"needs":        func(n *Node, v json.RawMessage) error { return decodeStrict(v, &n.Needs) },
	"needs_closed": func(n *Node, v json.RawMessage) error { return decodeStrict(v, &n.NeedsClosed) },
	"evidence":     func(n *Node, v json.RawMessage) error { return decodeText(v, &n.Evidence) },
}

// UnmarshalJSON reads a node object; every key besides the reserved ones
// becomes a field.
func (n *Node) UnmarshalJSON(data []byte) error {
	raw, err := decodeObject(data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidNode, err)
	}
	out, err := NodeFromFields(raw)
	if err != nil {
		return err
	}
	*n = out
	return nil
}

// NodeFromFields builds a node from the raw values of a node object, keyed by
// name, as UnmarshalJSON does once it has split the object. It lets a reader
// that already split the object (to keep its key order) decode each value once.
func NodeFromFields(raw map[string]json.RawMessage) (Node, error) {
	var out Node
	for key, value := range raw {
		var err error
		if dec, ok := nodeDecoders[key]; ok {
			err = dec(&out, value)
		} else {
			err = out.decodeField(key, value)
		}
		if err != nil {
			return Node{}, fmt.Errorf("%w: key %q: %w", ErrInvalidNode, key, err)
		}
	}
	return out, nil
}

// decodeText decodes a JSON string, without a decoder when it has no escapes.
func decodeText(raw json.RawMessage, into *string) error {
	if text, ok := fastText(raw); ok {
		*into = text
		return nil
	}
	return decodeStrict(raw, into)
}

// decodeTextList decodes a JSON array of strings, without a decoder when its
// strings have no escapes.
func decodeTextList(raw json.RawMessage, into *[]string) error {
	if list, ok := fastTextList(raw); ok {
		*into = list
		return nil
	}
	return decodeStrict(raw, into)
}

func (n *Node) decodeField(key string, value json.RawMessage) error {
	v, ok := fastValue(value)
	if !ok {
		var err error
		if v, err = decodeValue(value); err != nil {
			return err
		}
	}
	if n.Fields == nil {
		n.Fields = make(map[string]any)
	}
	n.Fields[key] = v
	return nil
}

// MarshalJSON writes a node object with its fields flattened; a field with a
// reserved name is refused.
func (n Node) MarshalJSON() ([]byte, error) {
	out, err := n.Object()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidNode, n.ID, err)
	}
	return data, nil
}

// Object returns the node as the flat object MarshalJSON writes: its fields
// beside id, state and deps (never null), and needs, needs_closed and evidence
// when they hold something. A field with a reserved name is refused.
func (n Node) Object() (map[string]any, error) {
	out := make(map[string]any, len(n.Fields)+len(reservedKeys))
	for key, value := range n.Fields {
		if slices.Contains(reservedKeys, key) {
			return nil, fmt.Errorf("%w: %s: field %q is reserved", ErrInvalidNode, n.ID, key)
		}
		out[key] = value
	}
	deps := n.Deps
	if deps == nil {
		deps = []string{}
	}
	out["id"], out["state"], out["deps"] = n.ID, n.State, deps
	if n.Successor != "" {
		out["successor"] = n.Successor
	}
	if len(n.Needs) > 0 {
		out["needs"] = n.Needs
	}
	if len(n.NeedsClosed) > 0 {
		out["needs_closed"] = n.NeedsClosed
	}
	if n.Evidence != "" {
		out["evidence"] = n.Evidence
	}
	return out, nil
}

func decodeObject(data []byte) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := decodeStrict(data, &raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("want a JSON object")
	}
	return raw, nil
}

// decodeStrict decodes exactly one JSON value and refuses trailing data.
func decodeStrict(data []byte, into any) error {
	if len(data) == 0 {
		return errors.New("missing value")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

func decodeFields(data []byte, into *map[string]any) error {
	v, err := decodeValue(data)
	if err != nil {
		return err
	}
	fields, ok := v.(map[string]any)
	if !ok {
		return errors.New("want an object")
	}
	*into = fields
	return nil
}

func decodeValue(data []byte) (any, error) {
	var v any
	if err := decodeStrict(data, &v); err != nil {
		return nil, err
	}
	return normalizeNumbers(v)
}

// normalizeNumbers replaces every json.Number in v, at any depth, by int64 or
// float64. It walks with an explicit stack, bounded by maxValueNodes containers.
func normalizeNumbers(v any) (any, error) {
	root := []any{v}
	stack := []any{root}
	for steps := 0; len(stack) > 0; steps++ {
		if steps > maxValueNodes {
			return nil, fmt.Errorf("value holds more than %d containers", maxValueNodes)
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		var err error
		switch c := top.(type) {
		case []any:
			stack, err = settleList(c, stack)
		case map[string]any:
			stack, err = settleMap(c, stack)
		}
		if err != nil {
			return nil, err
		}
	}
	return root[0], nil
}

func settleList(list []any, stack []any) ([]any, error) {
	for i := 0; i < len(list); i++ {
		v, err := settle(list[i], &stack)
		if err != nil {
			return nil, err
		}
		list[i] = v
	}
	return stack, nil
}

func settleMap(m map[string]any, stack []any) ([]any, error) {
	for key, item := range m {
		v, err := settle(item, &stack)
		if err != nil {
			return nil, err
		}
		m[key] = v
	}
	return stack, nil
}

// settle converts a number and queues a container for the walk.
func settle(item any, stack *[]any) (any, error) {
	switch v := item.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, nil
		}
		f, err := v.Float64()
		if err != nil {
			return nil, fmt.Errorf("number %s: %w", v, err)
		}
		return f, nil
	case []any, map[string]any:
		*stack = append(*stack, v)
	}
	return item, nil
}
