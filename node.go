// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// Limits that bound every loop over caller input.
const (
	// MaxNodes bounds the number of nodes in one graph.
	MaxNodes = 1 << 20
	// MaxDeps bounds the dependencies of one node.
	MaxDeps = 1 << 12
	// MaxEventsPerStep bounds the events of one [Graph.Step].
	MaxEventsPerStep = 1 << 16
	// MaxIDBytes bounds a node ID, a need and a ref ID.
	MaxIDBytes = 256
)

// Errors returned by the package. Every error wraps exactly one of them.
var (
	// ErrInvalidNode marks a node that is malformed, duplicated or over a limit.
	ErrInvalidNode = errors.New("pertica: invalid node")
	// ErrUnknownNode marks an event or dependency that names a node the graph does not hold.
	ErrUnknownNode = errors.New("pertica: unknown node")
	// ErrCycle marks a dependency edit or a node set that would close a cycle.
	ErrCycle = errors.New("pertica: dependency cycle")
	// ErrInvalidEvent marks an event that is malformed or refused by a check.
	ErrInvalidEvent = errors.New("pertica: invalid event")
	// ErrInvalidSnapshot marks a snapshot that does not match its graph or a malformed status text.
	ErrInvalidSnapshot = errors.New("pertica: invalid snapshot")
	// ErrMismatch marks a sparse result that differs from the full recompute.
	ErrMismatch = errors.New("pertica: sparse result differs from full recompute")
)

// State is the declared state of a node.
type State string

// The seven declared states.
const (
	StateIdea        State = "idea"
	StatePlanned     State = "planned"
	StateInProgress  State = "in progress"
	StateDonePartial State = "done-partial"
	StateDone        State = "done"
	StateDropped     State = "dropped"
	StateSuperseded  State = "superseded"
)

// Valid reports whether s is one of the seven declared states.
func (s State) Valid() bool {
	switch s {
	case StateIdea, StatePlanned, StateInProgress, StateDonePartial, StateDone, StateDropped, StateSuperseded:
		return true
	}
	return false
}

// Finished reports whether the declared state s satisfies a dependency: done
// or done-partial. Graph.Status also derives completion from done closers.
func (s State) Finished() bool {
	return s == StateDone || s == StateDonePartial
}

// Closed reports whether the declared state s is a closing state: dropped or
// superseded. A closed node never counts as done or as open; its dependants
// are not held by it.
func (s State) Closed() bool {
	return s == StateDropped || s == StateSuperseded
}

// ClosedNeed records a need that a need- event closed.
// Its fields marshal in the order of the reference files: need, ev, text.
type ClosedNeed struct {
	Need     string `json:"need"`
	Evidence string `json:"ev"`
	Text     string `json:"text"`
}

// Node is one node of the graph.
//
// Fields holds every other attribute (title, next, plan values, ref lists). The
// graph treats field values as immutable: it replaces them, never edits them in
// place. A ref list named in [Options.RefLists] is held as a sorted []string.
type Node struct {
	ID          string
	State       State
	Successor   string
	Deps        []string
	Needs       map[string]string
	NeedsClosed []ClosedNeed
	Evidence    string
	Fields      map[string]any
}

// NoteField is the field a note event appends to.
const NoteField = "next"

// reservedKeys are the node attributes that live outside Fields.
var reservedKeys = []string{"id", "state", "successor", "deps", "needs", "needs_closed", "evidence"}

func (n *Node) clone() Node {
	return Node{
		ID:          n.ID,
		State:       n.State,
		Successor:   n.Successor,
		Deps:        slices.Clone(n.Deps),
		Needs:       maps.Clone(n.Needs),
		NeedsClosed: slices.Clone(n.NeedsClosed),
		Evidence:    n.Evidence,
		Fields:      maps.Clone(n.Fields),
	}
}

// validID accepts IDs that the status text form can carry: no comma, no plus,
// no whitespace and no control characters.
func validID(id string) bool {
	return id != "" && len(id) <= MaxIDBytes &&
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0 &&
		!strings.ContainsAny(id, ",+")
}

// admit validates a node's own attributes and returns a normalized copy:
// dependencies in natural order, ref lists as sorted sets.
func (g *Graph) admit(in Node) (*Node, error) {
	if !validID(in.ID) {
		return nil, fmt.Errorf("%w: bad id %q", ErrInvalidNode, in.ID)
	}
	if !in.State.Valid() {
		return nil, fmt.Errorf("%w: %s: bad state %q", ErrInvalidNode, in.ID, in.State)
	}
	if err := admitSuccessor(in); err != nil {
		return nil, err
	}
	if len(in.Deps) > MaxDeps {
		return nil, fmt.Errorf("%w: %s: more than %d dependencies", ErrInvalidNode, in.ID, MaxDeps)
	}
	n := in.clone()
	slices.SortFunc(n.Deps, natCompare)
	for need := range n.Needs {
		if !g.validNeed(need) {
			return nil, fmt.Errorf("%w: %s: bad need %q", ErrInvalidNode, in.ID, need)
		}
	}
	if err := g.admitFields(&n); err != nil {
		return nil, err
	}
	return &n, nil
}

func admitSuccessor(in Node) error {
	if in.State == StateSuperseded && in.Successor == "" {
		return fmt.Errorf("%w: %s: state superseded requires successor", ErrInvalidNode, in.ID)
	}
	if in.State != StateSuperseded && in.Successor != "" {
		return fmt.Errorf("%w: %s: state %s cannot carry successor", ErrInvalidNode, in.ID, in.State)
	}
	if in.Successor != "" && !validID(in.Successor) {
		return fmt.Errorf("%w: %s: bad successor id %q", ErrInvalidNode, in.ID, in.Successor)
	}
	if in.Successor == in.ID {
		return fmt.Errorf("%w: %s: successor cannot name the node itself", ErrCycle, in.ID)
	}
	return nil
}

func (g *Graph) admitFields(n *Node) error {
	for key, value := range n.Fields {
		if slices.Contains(reservedKeys, key) {
			return fmt.Errorf("%w: %s: field %q is reserved", ErrInvalidNode, n.ID, key)
		}
		if !slices.Contains(g.opts.RefLists, key) {
			continue
		}
		list, err := refSet(value)
		if err != nil {
			return fmt.Errorf("%w: %s: ref list %q: %w", ErrInvalidNode, n.ID, key, err)
		}
		n.Fields[key] = list
	}
	return nil
}

// refSet turns a ref list given as []string or []any of strings into a sorted set.
func refSet(value any) ([]string, error) {
	var items []string
	switch list := value.(type) {
	case []string:
		items = slices.Clone(list)
	case []any:
		items = make([]string, 0, len(list))
		for i := 0; i < len(list); i++ {
			s, ok := list[i].(string)
			if !ok {
				return nil, fmt.Errorf("item %d is not a string", i)
			}
			items = append(items, s)
		}
	default:
		return nil, fmt.Errorf("want a list of strings, got %T", value)
	}
	if err := checkRefIDs(items); err != nil {
		return nil, err
	}
	if items == nil {
		items = []string{}
	}
	slices.Sort(items)
	return slices.Compact(items), nil
}

// checkRefIDs refuses blank and oversized ids. An empty list passes: a node may
// hold one (the reference evaluator left "answers": [] behind in real graphs);
// a ref event refuses an empty list itself.
func checkRefIDs(items []string) error {
	for i := 0; i < len(items); i++ {
		if strings.TrimSpace(items[i]) == "" || len(items[i]) > MaxIDBytes {
			return fmt.Errorf("item %d is empty or longer than %d bytes", i, MaxIDBytes)
		}
	}
	return nil
}

// checkDeps refuses unknown, duplicate and self dependencies of n against the graph.
func (g *Graph) checkDeps(n *Node) error {
	for i := 0; i < len(n.Deps); i++ {
		dep := n.Deps[i]
		if dep == n.ID {
			return fmt.Errorf("%w: %s depends on itself", ErrCycle, n.ID)
		}
		if _, ok := g.nodes[dep]; !ok {
			return fmt.Errorf("%w: %s depends on %q", ErrUnknownNode, n.ID, dep)
		}
		if i > 0 && n.Deps[i-1] == dep {
			return fmt.Errorf("%w: %s lists %s twice", ErrInvalidNode, n.ID, dep)
		}
	}
	return nil
}

// checkSuccessors checks that every superseded node's successor exists in the
// graph and that successor chains do not loop.
func (g *Graph) checkSuccessors() error {
	for id, n := range g.nodes {
		if n.State != StateSuperseded {
			continue
		}
		if _, ok := g.nodes[n.Successor]; !ok {
			return fmt.Errorf("%w: %s: successor %q does not exist", ErrUnknownNode, id, n.Successor)
		}
		if err := g.checkSuccessorCycle(id, n.Successor); err != nil {
			return err
		}
	}
	return nil
}

// checkSuccessorCycle traverses successor links from next and refuses cycles.
func (g *Graph) checkSuccessorCycle(start, next string) error {
	seen := map[string]struct{}{start: {}}
	curr := next
	for steps := 0; steps < len(g.nodes); steps++ {
		if curr == start {
			return fmt.Errorf("%w: successor cycle at %s", ErrCycle, start)
		}
		if _, ok := seen[curr]; ok {
			return fmt.Errorf("%w: successor cycle at %s", ErrCycle, curr)
		}
		seen[curr] = struct{}{}
		target, ok := g.nodes[curr]
		if !ok || target.State != StateSuperseded || target.Successor == "" {
			break
		}
		curr = target.Successor
	}
	return nil
}

// natCompare is NaturalOrder with a total tie-break: IDs that compare equal
// there ("a01", "a1") fall back to plain text order.
func natCompare(a, b string) int {
	if c := NaturalOrder(a, b); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// NaturalOrder compares IDs the way the reference evaluator's nat key does:
// runs of ASCII digits compare as numbers, everything else as text ("N2"
// before "N10"). IDs that differ only in leading zeros ("a01", "a1") compare
// equal, as they do there; a stable sort then keeps their input order.
func NaturalOrder(a, b string) int {
	x, y := a, b
	for steps := 0; steps <= len(a)+len(b); steps++ {
		var tx, ty string
		tx, x = cutRun(x, false)
		ty, y = cutRun(y, false)
		if c := strings.Compare(tx, ty); c != 0 {
			return c
		}
		if x == "" || y == "" {
			if c := compareEnds(x, y); c != 0 {
				return c
			}
			break
		}
		tx, x = cutRun(x, true)
		ty, y = cutRun(y, true)
		if c := compareDigits(tx, ty); c != 0 {
			return c
		}
	}
	return 0
}

// compareEnds orders two remainders of which at least one is empty: the shorter
// token list sorts first.
func compareEnds(x, y string) int {
	switch {
	case x == "" && y != "":
		return -1
	case x != "" && y == "":
		return 1
	}
	return 0
}

// cutRun splits s after its leading run of digits (digits true) or non-digits.
func cutRun(s string, digits bool) (string, string) {
	end := strings.IndexFunc(s, func(r rune) bool { return isDigit(r) != digits })
	if end < 0 {
		return s, ""
	}
	return s[:end], s[end:]
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func compareDigits(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}
