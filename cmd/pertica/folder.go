// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/plurano/pertica"
	"github.com/plurano/pertica/plan"
)

// maxEvents bounds the lines of the event log.
const maxEvents = 1 << 22

// options are the library options of the controller's planning graph.
func options() pertica.Options {
	return pertica.Options{
		Settable: plan.Settable,
		CheckFields: func(kind pertica.EventKind, fields map[string]any) error {
			return plan.Check(kind == pertica.EventAdd, fields)
		},
	}
}

// eventLine is one line of the event log: its bytes and the parsed event.
type eventLine struct {
	raw  []byte
	ev   pertica.Event
	line int // line number in the log, from 1
	end  int // byte offset just after the line (and its newline)
}

// archiveSegment is one archived segment of the event log in dag-events.archive.
type archiveSegment struct {
	Name   string `json:"name"`
	Events int    `json:"events"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// folder is a planning folder as read from disk.
type folder struct {
	dir      string
	dag      object   // top-level object of program-dag.json
	nodeObjs []object // its node objects, in file order
	nodes    []pertica.Node
	applied  int                       // events folded so far, from dag-status.json
	status   map[string]pertica.Status // stored statuses; empty before the first run
	archive  []archiveSegment          // archived event-log segments, from dag-status.json
	events   []eventLine
	logBytes []byte // the event log as read
	// prefixBytes and prefixHash pin the folded prefix of the log, from
	// dag-status.json; nil when the status does not record them.
	prefixBytes *int
	prefixHash  string
}

func (f *folder) path(name string) string { return filepath.Join(f.dir, name) }

func loadFolder(ctx context.Context, dir string) (*folder, error) {
	f := &folder{dir: dir}
	if err := f.loadDag(ctx); err != nil {
		return nil, err
	}
	if err := f.loadStatus(ctx); err != nil {
		return nil, err
	}
	if err := f.loadEvents(ctx); err != nil {
		return nil, err
	}
	if err := f.checkPrefix(); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *folder) loadDag(ctx context.Context) error {
	data, err := readBounded(ctx, f.path(dagName), maxDagBytes)
	if err != nil {
		return err
	}
	if f.dag, f.nodeObjs, err = parseDag(data); err != nil {
		return fmt.Errorf("%s: %w", dagName, err)
	}
	f.nodes = make([]pertica.Node, 0, len(f.nodeObjs))
	for i, obj := range f.nodeObjs {
		n, err := pertica.NodeFromFields(obj.vals)
		if err != nil {
			return fmt.Errorf("%s: node %d: %w", dagName, i, err)
		}
		f.nodes = append(f.nodes, n)
	}
	return nil
}

// statusFile is dag-status.json.
type statusFile struct {
	Applied int `json:"applied"`
	// AppliedBytes and AppliedSHA256 pin the folded prefix of the log: its
	// length and its hash. A status without them (written by the reference
	// evaluator) is accepted as it is.
	AppliedBytes  *int                      `json:"applied_bytes,omitempty"`
	AppliedSHA256 string                    `json:"applied_sha256,omitempty"`
	Archive       []archiveSegment          `json:"archive,omitempty"`
	At            string                    `json:"at"`
	Rules         string                    `json:"rules,omitempty"`
	Status        map[string]pertica.Status `json:"status"`
}

func (f *folder) loadStatus(ctx context.Context) error {
	data, ok, err := readOptional(ctx, f.path(statusName), maxStatusBytes)
	if err != nil || !ok {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var snap statusFile
	if err := dec.Decode(&snap); err != nil {
		return fmt.Errorf("%s: %w", statusName, err)
	}
	if snap.Applied < 0 {
		return fmt.Errorf("%s: applied is negative", statusName)
	}
	f.applied, f.status, f.archive = snap.Applied, snap.Status, snap.Archive
	f.prefixBytes, f.prefixHash = snap.AppliedBytes, snap.AppliedSHA256
	if snap.Rules != pertica.StatusRules {
		f.status = nil // stored under other status rules: the next run recomputes every node
	}
	return nil
}

func (f *folder) archiveTotals() (events, totalBytes int) {
	for _, seg := range f.archive {
		events += seg.Events
		totalBytes += seg.Bytes
	}
	return events, totalBytes
}

// checkPrefix refuses a log whose folded prefix changed since the status was
// written: shorter than the recorded length, another hash, or another count
// of events in it. The log only grows by appends, so a change means history
// was rewritten.
func (f *folder) checkPrefix() error {
	if f.prefixBytes == nil {
		return nil
	}
	end := *f.prefixBytes
	where := fmt.Sprintf("the first %d events (to byte %d)", f.applied, end)
	if f.applied > 0 && f.applied <= len(f.events) {
		where = fmt.Sprintf("lines 1 to %d (byte %d)", f.events[f.applied-1].line, end)
	}
	if end < 0 || end > len(f.logBytes) {
		return fmt.Errorf("%s is shorter than the folded prefix, %s: refused", eventsName, where)
	}
	if sum := sha256.Sum256(f.logBytes[:end]); hex.EncodeToString(sum[:]) != f.prefixHash {
		return fmt.Errorf("%s changed in %s, which run already folded: refused", eventsName, where)
	}
	if f.applied > len(f.events) || (f.applied > 0 && f.events[f.applied-1].end != end) {
		return fmt.Errorf("%s: %d events applied, but its folded prefix ends elsewhere (byte %d): refused", eventsName, f.applied, end)
	}
	return nil
}

// prefixOf returns the length and hash of the log up to the end of its last event.
func (f *folder) prefixOf() (int, string) {
	end := 0
	if len(f.events) > 0 {
		end = f.events[len(f.events)-1].end
	}
	sum := sha256.Sum256(f.logBytes[:end])
	return end, hex.EncodeToString(sum[:])
}

func (f *folder) loadEvents(ctx context.Context) error {
	data, ok, err := readOptional(ctx, f.path(eventsName), maxEventsBytes)
	if err != nil || !ok {
		return err
	}
	f.logBytes = data
	rest, end := data, 0
	for lineNo := 1; lineNo <= len(data)+1 && len(rest) > 0; lineNo++ {
		rawLine, after, hasNL := bytes.Cut(rest, []byte{'\n'})
		rest = after
		end += len(rawLine)
		if hasNL {
			end++ // the newline
		}
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		if len(f.events) >= maxEvents {
			return fmt.Errorf("%s holds more than %d events", eventsName, maxEvents)
		}
		ev, err := parseHistoryEvent(line)
		if err != nil {
			return fmt.Errorf("%s line %d: %w", eventsName, lineNo, err)
		}
		f.events = append(f.events, eventLine{raw: line, ev: ev, line: lineNo, end: end})
	}
	return nil
}

// historyIgnored is the allow-list of keys a logged event may carry beyond
// its kind's own, per kind: keys the reference evaluator accepted and ignored,
// found in real history. Reading the log drops them; ev refuses them in new
// events, so new history stays clean. Nothing outside this list is accepted.
var historyIgnored = map[pertica.EventKind][]string{
	// need- closes the need on every node carrying it; the reference ignored a node key.
	pertica.EventNeedClose: {"node"},
}

// parseHistoryEvent parses one logged event: the strict event form, after
// dropping the keys historyIgnored allows for its kind.
func parseHistoryEvent(line []byte) (pertica.Event, error) {
	var head struct {
		K string `json:"k"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return pertica.ParseEvent(line)
	}
	ignored := historyIgnored[pertica.EventKind(head.K)]
	if len(ignored) == 0 {
		return pertica.ParseEvent(line)
	}
	obj, err := parseObject(line)
	if err != nil {
		return pertica.Event{}, err
	}
	kept := object{vals: make(map[string]json.RawMessage, len(obj.keys))}
	for _, key := range obj.keys {
		if !slices.Contains(ignored, key) {
			kept.set(key, obj.vals[key])
		}
	}
	var buf bytes.Buffer
	if err := kept.compact(&buf); err != nil {
		return pertica.Event{}, err
	}
	return pertica.ParseEvent(buf.Bytes())
}

// fresh returns the events not folded yet.
func (f *folder) fresh() ([]eventLine, error) {
	if f.applied > len(f.events) {
		return nil, fmt.Errorf("%s says %d events applied, but %s holds %d", statusName, f.applied, eventsName, len(f.events))
	}
	return f.events[f.applied:], nil
}

func eventsOf(lines []eventLine) []pertica.Event {
	out := make([]pertica.Event, 0, len(lines))
	for _, line := range lines {
		out = append(out, line.ev)
	}
	return out
}

// order returns the node IDs in file order, then the IDs the events add.
func (f *folder) order(fresh []eventLine) []string {
	ids := make([]string, 0, len(f.nodes)+len(fresh))
	for _, n := range f.nodes {
		ids = append(ids, n.ID)
	}
	for _, line := range fresh {
		if line.ev.Kind == pertica.EventAdd && line.ev.New != nil {
			ids = append(ids, line.ev.New.ID)
		}
	}
	return ids
}

// origins maps every node ID to the object it came from: its node in the file,
// or the node of the add event that brought it.
func (f *folder) origins(fresh []eventLine) (map[string]object, error) {
	out := make(map[string]object, len(f.nodeObjs)+len(fresh))
	for i, obj := range f.nodeObjs {
		out[f.nodes[i].ID] = obj
	}
	for _, line := range fresh {
		if line.ev.Kind != pertica.EventAdd || line.ev.New == nil {
			continue
		}
		event, err := parseObject(line.raw)
		if err != nil {
			return nil, err
		}
		node, err := parseObject(event.vals["node"])
		if err != nil {
			return nil, fmt.Errorf("add %s: %w", line.ev.New.ID, err)
		}
		out[line.ev.New.ID] = node
	}
	return out, nil
}

// renderDag writes program-dag.json the way the reference does (json.dumps with
// indent=1): every key the file had keeps its place and its bytes unless its
// value changed; new keys follow.
func (f *folder) renderDag(g *pertica.Graph, fresh []eventLine) ([]byte, error) {
	origins, err := f.origins(fresh)
	if err != nil {
		return nil, err
	}
	hints, err := keyHints(fresh, g)
	if err != nil {
		return nil, err
	}
	enc := newValueEncoder()
	var nodes bytes.Buffer
	nodes.WriteByte('[')
	for i, id := range f.order(fresh) {
		if i > 0 {
			nodes.WriteByte(',')
		}
		n, ok := g.Node(id)
		if !ok {
			return nil, fmt.Errorf("node %s is not in the graph", id)
		}
		if err := renderNode(&nodes, enc, n, origins[id], hints[id]); err != nil {
			return nil, fmt.Errorf("node %s: %w", id, err)
		}
	}
	nodes.WriteByte(']')
	top := object{keys: append([]string(nil), f.dag.keys...), vals: make(map[string]json.RawMessage, len(f.dag.keys))}
	for key, value := range f.dag.vals {
		top.vals[key] = value
	}
	top.vals["nodes"] = nodes.Bytes()
	return indented(top, " ")
}

// renderNode writes one node: its object (Node.Object, keys in sorted order,
// as encoding/json orders a map) laid over the object it came from.
func renderNode(buf *bytes.Buffer, enc *valueEncoder, n pertica.Node, origin object, hint []string) error {
	values, err := n.Object()
	if err != nil {
		return err
	}
	fresh := object{keys: slices.Sorted(maps.Keys(values)), vals: make(map[string]json.RawMessage, len(values))}
	for _, key := range fresh.keys {
		if fresh.vals[key], err = enc.encode(values[key]); err != nil {
			return fmt.Errorf("value of %q: %w", key, err)
		}
	}
	if origin.vals == nil {
		origin = object{vals: map[string]json.RawMessage{}}
	}
	return merge(origin, fresh, hint).compact(buf)
}

// renderStatus writes dag-status.json the way the reference does (json.dumps
// with indent=0), statuses in node order.
func renderStatus(applied, appliedBytes int, appliedHash, at string, ids []string, snap map[string]pertica.Status, archive []archiveSegment) ([]byte, error) {
	status := object{vals: make(map[string]json.RawMessage, len(ids))}
	for _, id := range ids {
		st, ok := snap[id]
		if !ok {
			return nil, fmt.Errorf("no status for %s", id)
		}
		text, err := encodePlain(st.String())
		if err != nil {
			return nil, err
		}
		status.set(id, text)
	}
	var buf bytes.Buffer
	if err := status.compact(&buf); err != nil {
		return nil, err
	}
	top := object{vals: make(map[string]json.RawMessage, 7)}
	top.set("applied", json.RawMessage(fmt.Sprint(applied)))
	top.set("applied_bytes", json.RawMessage(fmt.Sprint(appliedBytes)))
	hash, err := encodePlain(appliedHash)
	if err != nil {
		return nil, err
	}
	top.set("applied_sha256", hash)
	if len(archive) > 0 {
		rawArchive, err := encodePlain(archive)
		if err != nil {
			return nil, err
		}
		top.set("archive", rawArchive)
	}
	quoted, err := encodePlain(at)
	if err != nil {
		return nil, err
	}
	top.set("at", quoted)
	rules, err := encodePlain(pertica.StatusRules)
	if err != nil {
		return nil, err
	}
	top.set("rules", rules)
	top.set("status", buf.Bytes())
	return indented(top, "")
}

// indented lays out an object like Python's json.dumps with the given indent.
func indented(o object, indent string) ([]byte, error) {
	var compact, out bytes.Buffer
	if err := o.compact(&compact); err != nil {
		return nil, err
	}
	if err := json.Indent(&out, compact.Bytes(), "", indent); err != nil {
		return nil, errors.Join(errors.New("lay out JSON"), err)
	}
	return asciiEscape(out.Bytes()), nil
}
