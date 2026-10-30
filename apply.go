// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// EventKind names what an event changes.
type EventKind string

// The eight event kinds of the reference evaluator.
const (
	EventState     EventKind = "state" // declared state changes
	EventNeedOpen  EventKind = "need+" // a node gains an open need
	EventNeedClose EventKind = "need-" // a need closes on every node carrying it
	EventAdd       EventKind = "add"   // a new node
	EventEdge      EventKind = "edge"  // dependency edits; cycles are refused
	EventSet       EventKind = "set"   // fields are replaced
	EventNote      EventKind = "note"  // text is appended to the next field
	EventRef       EventKind = "ref"   // ids are added to or dropped from ref lists
)

// Event is one fact entering the graph. Which attributes count depends on Kind:
//
//	state  Node, State, Evidence (optional)
//	need+  Node, Need, Text
//	need-  Need, Evidence
//	add    New
//	edge   Node, AddDeps, DropDeps
//	set    Node, Fields
//	note   Node, Text
//	ref    Node, AddRefs, DropRefs
//
// Meta carries provenance (ts, by) that the graph keeps no record of.
type Event struct {
	Kind      EventKind
	Node      string
	State     State
	Successor string
	Need      string
	Text      string
	Evidence  string
	New       *Node
	AddDeps   []string
	DropDeps  []string
	Fields    map[string]any
	AddRefs   map[string][]string
	DropRefs  map[string][]string
	Meta      map[string]string
}

// txn applies a batch of events and can undo it. saved holds the pre-image of
// every node the batch changed; a nil pre-image marks a node the batch added.
type txn struct {
	g       *Graph
	saved   map[string]*Node
	touched map[string]struct{}
}

func (g *Graph) begin() *txn {
	return &txn{g: g, saved: make(map[string]*Node), touched: make(map[string]struct{})}
}

// keep saves the pre-image of a node once, marks it touched and returns the live node.
func (t *txn) keep(id string) *Node {
	n := t.g.nodes[id]
	if _, ok := t.saved[id]; !ok {
		pre := n.clone()
		t.saved[id] = &pre
	}
	t.touched[id] = struct{}{}
	return n
}

func (t *txn) rollback() {
	for id, pre := range t.saved {
		if pre == nil {
			delete(t.g.nodes, id)
			continue
		}
		t.g.nodes[id] = pre
	}
	t.g.reindex()
}

var appliers = map[EventKind]func(*txn, Event) error{
	EventState:     (*txn).applyState,
	EventNeedOpen:  (*txn).applyNeedOpen,
	EventNeedClose: (*txn).applyNeedClose,
	EventAdd:       (*txn).applyAdd,
	EventEdge:      (*txn).applyEdge,
	EventSet:       (*txn).applySet,
	EventNote:      (*txn).applyNote,
	EventRef:       (*txn).applyRef,
}

func (t *txn) apply(ev Event) error {
	fn, ok := appliers[ev.Kind]
	if !ok {
		return fmt.Errorf("%w: unknown event kind %q", ErrInvalidEvent, ev.Kind)
	}
	return fn(t, ev)
}

func (t *txn) known(ev Event) error {
	if _, ok := t.g.nodes[ev.Node]; !ok {
		return fmt.Errorf("%w: %s: %q", ErrUnknownNode, ev.Kind, ev.Node)
	}
	return nil
}

func (t *txn) applyState(ev Event) error {
	if err := t.known(ev); err != nil {
		return err
	}
	if !ev.State.Valid() {
		return fmt.Errorf("%w: state: bad state %q", ErrInvalidEvent, ev.State)
	}
	if ev.State == StateSuperseded {
		if ev.Successor == "" {
			return fmt.Errorf("%w: state superseded of %s requires successor", ErrInvalidEvent, ev.Node)
		}
		if _, ok := t.g.nodes[ev.Successor]; !ok {
			return fmt.Errorf("%w: state superseded of %s: successor %q does not exist", ErrUnknownNode, ev.Node, ev.Successor)
		}
		if err := t.g.checkSuccessorCycle(ev.Node, ev.Successor); err != nil {
			return err
		}
	} else if ev.Successor != "" {
		return fmt.Errorf("%w: state %s of %s cannot carry successor", ErrInvalidEvent, ev.State, ev.Node)
	}
	n := t.keep(ev.Node)
	n.State = ev.State
	n.Successor = ev.Successor
	if ev.Evidence != "" {
		n.Evidence = ev.Evidence
	}
	return nil
}

func (t *txn) applyNeedOpen(ev Event) error {
	if err := t.known(ev); err != nil {
		return err
	}
	if !t.g.validNeed(ev.Need) {
		return fmt.Errorf("%w: need+: bad need %q", ErrInvalidEvent, ev.Need)
	}
	n := t.keep(ev.Node)
	if n.Needs == nil {
		n.Needs = make(map[string]string, 1)
	}
	n.Needs[ev.Need] = ev.Text
	addTo(t.g.carry, ev.Need, n.ID)
	return nil
}

func (t *txn) applyNeedClose(ev Event) error {
	if !t.g.validNeed(ev.Need) {
		return fmt.Errorf("%w: need-: bad need %q", ErrInvalidEvent, ev.Need)
	}
	holders := sortedKeys(t.g.carry[ev.Need])
	for i := 0; i < len(holders); i++ {
		n := t.keep(holders[i])
		n.NeedsClosed = append(n.NeedsClosed, ClosedNeed{Need: ev.Need, Text: n.Needs[ev.Need], Evidence: ev.Evidence})
		delete(n.Needs, ev.Need)
		if len(n.Needs) == 0 {
			n.Needs = nil
		}
	}
	delete(t.g.carry, ev.Need)
	return nil
}

func (t *txn) applyAdd(ev Event) error {
	if ev.New == nil {
		return fmt.Errorf("%w: add: no node", ErrInvalidEvent)
	}
	if len(t.g.nodes) >= MaxNodes {
		return fmt.Errorf("%w: add: graph holds %d nodes", ErrInvalidNode, MaxNodes)
	}
	n, err := t.g.admit(*ev.New)
	if err != nil {
		return fmt.Errorf("add: %w", err)
	}
	if _, dup := t.g.nodes[n.ID]; dup {
		return fmt.Errorf("%w: add: node %s exists", ErrInvalidNode, n.ID)
	}
	if err := t.g.checkDeps(n); err != nil {
		return fmt.Errorf("add: %w", err)
	}
	if err := t.g.checkNodeSuccessor(n); err != nil {
		return err
	}
	if err := t.g.checkFields(EventAdd, n.Fields); err != nil {
		return err
	}
	t.g.nodes[n.ID] = n
	t.saved[n.ID] = nil
	t.touched[n.ID] = struct{}{}
	for i := 0; i < len(n.Deps); i++ {
		t.g.link(n.Deps[i], n.ID)
	}
	for need := range n.Needs {
		addTo(t.g.carry, need, n.ID)
	}
	return nil
}

func (g *Graph) checkNodeSuccessor(n *Node) error {
	if n.State != StateSuperseded {
		return nil
	}
	if _, ok := g.nodes[n.Successor]; !ok {
		return fmt.Errorf("%w: add %s: successor %q does not exist", ErrUnknownNode, n.ID, n.Successor)
	}
	return g.checkSuccessorCycle(n.ID, n.Successor)
}

func (t *txn) applyEdge(ev Event) error {
	if err := t.known(ev); err != nil {
		return err
	}
	next, err := t.edgeResult(ev)
	if err != nil {
		return err
	}
	n := t.keep(ev.Node)
	for i := 0; i < len(n.Deps); i++ {
		t.g.unlink(n.Deps[i], n.ID)
	}
	n.Deps = next
	for i := 0; i < len(next); i++ {
		t.g.link(next[i], n.ID)
	}
	return nil
}

// edgeResult computes the dependencies after an edge event and refuses unknown
// dependencies and any added edge that closes a cycle.
func (t *txn) edgeResult(ev Event) ([]string, error) {
	current := t.g.nodes[ev.Node].Deps
	if len(ev.AddDeps) > MaxDeps || len(ev.DropDeps) > MaxDeps {
		return nil, fmt.Errorf("%w: edge: more than %d dependencies", ErrInvalidEvent, MaxDeps)
	}
	next := slices.Clone(current)
	for i := 0; i < len(ev.AddDeps); i++ {
		dep := ev.AddDeps[i]
		if _, ok := t.g.nodes[dep]; !ok {
			return nil, fmt.Errorf("%w: edge: unknown dependency %q of %s", ErrUnknownNode, dep, ev.Node)
		}
		if slices.Contains(next, dep) {
			continue
		}
		if dep == ev.Node || t.g.dependsOn(dep, ev.Node) {
			return nil, fmt.Errorf("%w: edge refused for %s: %s depends on it", ErrCycle, ev.Node, dep)
		}
		next = append(next, dep)
	}
	next = slices.DeleteFunc(next, func(d string) bool { return slices.Contains(ev.DropDeps, d) })
	if len(next) > MaxDeps {
		return nil, fmt.Errorf("%w: edge: %s would have more than %d dependencies", ErrInvalidEvent, ev.Node, MaxDeps)
	}
	slices.SortFunc(next, natCompare)
	return next, nil
}

func (t *txn) applySet(ev Event) error {
	if err := t.known(ev); err != nil {
		return err
	}
	var refused []string
	for key := range ev.Fields {
		if !t.g.settable(key) {
			refused = append(refused, key)
		}
	}
	if len(refused) > 0 {
		slices.Sort(refused)
		return fmt.Errorf("%w: set: fields not settable: %s", ErrInvalidEvent, strings.Join(refused, ", "))
	}
	if err := t.g.checkFields(EventSet, ev.Fields); err != nil {
		return err
	}
	n := t.keep(ev.Node)
	if n.Fields == nil {
		n.Fields = make(map[string]any, len(ev.Fields))
	}
	for key, value := range ev.Fields {
		n.Fields[key] = value
	}
	return nil
}

func (g *Graph) settable(key string) bool {
	if slices.Contains(reservedKeys, key) || slices.Contains(g.opts.RefLists, key) {
		return false
	}
	return len(g.opts.Settable) == 0 || slices.Contains(g.opts.Settable, key)
}

func (g *Graph) checkFields(kind EventKind, fields map[string]any) error {
	if g.opts.CheckFields == nil {
		return nil
	}
	if err := g.opts.CheckFields(kind, fields); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalidEvent, kind, err)
	}
	return nil
}

// applyNote appends to the next field; a set would replace it and lose the history.
func (t *txn) applyNote(ev Event) error {
	if err := t.known(ev); err != nil {
		return err
	}
	if strings.TrimSpace(ev.Text) == "" {
		return fmt.Errorf("%w: note: empty text", ErrInvalidEvent)
	}
	prev, isString := t.g.nodes[ev.Node].Fields[NoteField].(string)
	if _, present := t.g.nodes[ev.Node].Fields[NoteField]; present && !isString {
		return fmt.Errorf("%w: note: field %s of %s is not text", ErrInvalidEvent, NoteField, ev.Node)
	}
	n := t.keep(ev.Node)
	if n.Fields == nil {
		n.Fields = make(map[string]any, 1)
	}
	n.Fields[NoteField] = strings.Trim(prev+" | "+ev.Text, " |")
	return nil
}

// applyRef keeps every ref list a sorted set: linking an id twice changes
// nothing, a dropped id leaves the list and an emptied list is removed.
func (t *txn) applyRef(ev Event) error {
	if err := t.known(ev); err != nil {
		return err
	}
	if err := t.g.checkRefEvent(ev); err != nil {
		return err
	}
	if err := t.g.checkValues(ev); err != nil {
		return err
	}
	n := t.keep(ev.Node)
	if n.Fields == nil {
		n.Fields = make(map[string]any, len(ev.AddRefs))
	}
	for i := 0; i < len(t.g.opts.RefLists); i++ {
		name := t.g.opts.RefLists[i]
		add, hasAdd := ev.AddRefs[name]
		drop, hasDrop := ev.DropRefs[name]
		if !hasAdd && !hasDrop {
			continue
		}
		list := slices.Concat(refList(n, name), add)
		list = slices.DeleteFunc(list, func(id string) bool { return slices.Contains(drop, id) })
		slices.Sort(list)
		if list = slices.Compact(list); len(list) == 0 {
			delete(n.Fields, name)
			continue
		}
		n.Fields[name] = list
	}
	return nil
}

func refList(n *Node, name string) []string {
	// A missing list is an empty one; admit holds every present list as []string.
	if list, ok := n.Fields[name].([]string); ok {
		return list
	}
	return nil
}

func (g *Graph) checkRefEvent(ev Event) error {
	if len(ev.AddRefs)+len(ev.DropRefs) == 0 {
		return fmt.Errorf("%w: ref: needs a non-empty list of ids under one of %s", ErrInvalidEvent, strings.Join(g.opts.RefLists, ", "))
	}
	for _, lists := range []map[string][]string{ev.AddRefs, ev.DropRefs} {
		for name, ids := range lists {
			if !slices.Contains(g.opts.RefLists, name) {
				return fmt.Errorf("%w: ref: unknown list %q, want one of %s", ErrInvalidEvent, name, strings.Join(g.opts.RefLists, ", "))
			}
			if len(ids) == 0 {
				return fmt.Errorf("%w: ref: list %s is empty", ErrInvalidEvent, name)
			}
			if err := checkRefIDs(ids); err != nil {
				return fmt.Errorf("%w: ref: list %s: %w", ErrInvalidEvent, name, err)
			}
		}
	}
	return nil
}

// repoPattern is an owner/repo name as GitHub allows it.
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9_.-]{1,100}$`)

// checkValues refuses added ids the checked ref lists do not allow. A helps,
// consumers_planned, absorbed or closes id must be another existing node; a
// helps id must not be a dependency, which already holds the node back where a
// helps link never does. A checks value must suit a rule node (checkChecks). A
// consumers_measured value must be owner/repo. Drops are not checked.
func (g *Graph) checkValues(ev Event) error {
	for _, name := range []string{HelpsList, ConsumersPlannedList, AbsorbedList, ClosesList} {
		if err := g.checkNodeIDs(ev, name); err != nil {
			return err
		}
	}
	if err := g.checkChecks(ev); err != nil {
		return err
	}
	if !slices.Contains(g.opts.RefLists, ConsumersMeasuredList) {
		return nil
	}
	for _, repo := range ev.AddRefs[ConsumersMeasuredList] {
		if !repoPattern.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
			return fmt.Errorf("%w: ref: %s of %s: %q is not owner/repo", ErrInvalidEvent, ConsumersMeasuredList, ev.Node, repo)
		}
	}
	return nil
}

// checkNodeIDs refuses an id added to the list name (helps, consumers_planned,
// absorbed, closes) that is no node or the node itself, and for helps also one
// of the node's dependencies.
func (g *Graph) checkNodeIDs(ev Event, name string) error {
	if !slices.Contains(g.opts.RefLists, name) {
		return nil
	}
	for _, id := range ev.AddRefs[name] {
		if _, ok := g.nodes[id]; !ok {
			return fmt.Errorf("%w: ref: %s of %s: %s, no such node", ErrUnknownNode, name, ev.Node, id)
		}
		if id == ev.Node {
			return fmt.Errorf("%w: ref: %s of %s cannot name the node itself", ErrInvalidEvent, name, id)
		}
		if name == HelpsList && slices.Contains(g.nodes[ev.Node].Deps, id) {
			return fmt.Errorf("%w: ref: %s is already a dependency of %s, not a helps link", ErrInvalidEvent, id, ev.Node)
		}
	}
	return nil
}

// checkName is the name part of a checks value: an allow-list of characters
// that file names, flow ids, invariant names and command tokens use.
var checkName = regexp.MustCompile(`^[A-Za-z0-9._/@+=:-]+$`)

// scriptName is the name part of a script check: a path in checkName's charset,
// one '#', and a text part of letters, digits, single spaces and . _ / @ + = : , -
var scriptName = regexp.MustCompile(`^[A-Za-z0-9._/@+=:-]+#[A-Za-z0-9._/@+=:,-]+(?: [A-Za-z0-9._/@+=:,-]+)*$`)

// ciName is the name part of a ci check: four non-empty slash-separated parts
// using checkName's charset.
var ciName = regexp.MustCompile(`^[A-Za-z0-9._@+=:-]+/[A-Za-z0-9._@+=:-]+/[A-Za-z0-9._@+=:-]+/[A-Za-z0-9._@+=:-]+$`)

func validCheckName(kind, name string) bool {
	if len(name) == 0 || len(name) > MaxIDBytes {
		return false
	}
	switch kind {
	case "script":
		return scriptName.MatchString(name)
	case "ci":
		return ciName.MatchString(name)
	default:
		return checkName.MatchString(name)
	}
}

// checkChecks refuses a checks list added to a node whose kind is not rule, and
// a value that is not kind:name with a kind from CheckKinds.
func (g *Graph) checkChecks(ev Event) error {
	values := ev.AddRefs[ChecksList]
	if len(values) == 0 || !slices.Contains(g.opts.RefLists, ChecksList) {
		return nil
	}
	if kind, ok := g.nodes[ev.Node].Fields["kind"].(string); !ok || kind != "rule" {
		return fmt.Errorf("%w: ref: %s of %s: only a rule node takes checks, its kind is %q", ErrInvalidEvent, ChecksList, ev.Node, kind)
	}
	for _, value := range values {
		kind, name, ok := strings.Cut(value, ":")
		if !ok || !slices.Contains(CheckKinds, kind) || !validCheckName(kind, name) {
			return fmt.Errorf("%w: ref: %s of %s: %q is not kind:name with a kind of %s", ErrInvalidEvent, ChecksList, ev.Node, value, strings.Join(CheckKinds, ", "))
		}
	}
	return nil
}
