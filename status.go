// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"fmt"
	"slices"
	"strings"
)

// Kind is the computed kind of a node's status.
type Kind uint8

// The six status kinds.
const (
	Ready Kind = iota
	Blocked
	Waiting
	Active
	Done
	Closed
)

var kindNames = [...]string{Ready: "ready", Blocked: "blocked", Waiting: "waiting", Active: "active", Done: "done", Closed: "closed"}

// String returns the kind's name.
func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return fmt.Sprintf("kind(%d)", k)
}

// Status is the computed status of one node.
type Status struct {
	Kind Kind
	// Open lists, sorted, the unfinished dependencies of a blocked or active node,
	// or the open needs of a waiting node.
	Open []string
	// Finished satisfies dependents: state done or done-partial, or closed by
	// a declared done node. A done-partial node can still have open remainder work.
	Finished bool
	// Partial marks an active node whose state is done-partial: a remainder is open.
	Partial bool
	// ClosedBy names declared done nodes whose closes lists finish this node,
	// in natural order, unique and bounded by MaxNodes. An independently done
	// node has no closure provenance. Derived closure never makes a node a closer.
	ClosedBy []string
}

// StatusRules names the rules [evaluate] applies. A stored snapshot made under other
// rules is recomputed in full, never resumed: a rule change reaches nodes no event
// touches (needs first, done-partial as active work, derived closes completion,
// closing states dropped and superseded).
const StatusRules = "needs-first.closes.v3"

// String returns the text form the reference evaluator stores: "ready",
// "blocked:A,B", "waiting:decision:x", "active", "active ahead:C", "done", with a
// trailing "+" when the node is finished. Derived closure is represented as
// "done closed by:R1,R2+", preserving provenance in stored snapshots.
func (s Status) String() string {
	var b strings.Builder
	b.WriteString(s.Kind.String())
	if s.Partial {
		b.WriteString(" partial")
	}
	if len(s.Open) > 0 {
		if s.Kind == Active {
			b.WriteString(" ahead")
		}
		b.WriteByte(':')
		b.WriteString(strings.Join(s.Open, ","))
	}
	if len(s.ClosedBy) > 0 {
		b.WriteString(" closed by:")
		b.WriteString(strings.Join(s.ClosedBy, ","))
	}
	if s.Finished {
		b.WriteByte('+')
	}
	return b.String()
}

// Equal reports whether two statuses are the same.
func (s Status) Equal(o Status) bool {
	return s.Kind == o.Kind && s.Finished == o.Finished && s.Partial == o.Partial &&
		slices.Equal(s.Open, o.Open) && slices.Equal(s.ClosedBy, o.ClosedBy)
}

func (s Status) clone() Status {
	s.Open = slices.Clone(s.Open)
	s.ClosedBy = slices.Clone(s.ClosedBy)
	return s
}

// MarshalText returns the text form of [Status.String].
func (s Status) MarshalText() ([]byte, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	return []byte(s.String()), nil
}

// UnmarshalText reads the text form of [Status.String].
func (s *Status) UnmarshalText(text []byte) error {
	parsed, err := ParseStatus(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// ParseStatus reads the text form of [Status.String].
func ParseStatus(text string) (Status, error) {
	var s Status
	body, finished := strings.CutSuffix(text, "+")
	s.Finished = finished
	if closers, ok := strings.CutPrefix(body, "done closed by:"); ok {
		body, s.ClosedBy = "done", strings.Split(closers, ",")
	}
	head, list, hasList := strings.Cut(body, ":")
	head, s.Partial = cutPartial(head)
	kind, ok := kindOfHead(head, hasList)
	if !ok {
		return Status{}, fmt.Errorf("%w: unknown status %q", ErrInvalidSnapshot, text)
	}
	s.Kind = kind
	if hasList {
		s.Open = strings.Split(list, ",")
	}
	if err := s.validate(); err != nil {
		return Status{}, fmt.Errorf("%q: %w", text, err)
	}
	return s, nil
}

// cutPartial reads the partial mark of "active partial" and "active partial ahead".
func cutPartial(head string) (string, bool) {
	if rest, ok := strings.CutPrefix(head, "active partial"); ok && (rest == "" || rest == " ahead") {
		return "active" + rest, true
	}
	return head, false
}

// kindOfHead is the kind a status head names, given whether an open list follows.
func kindOfHead(head string, hasList bool) (Kind, bool) {
	switch {
	case head == "active ahead" && hasList:
		return Active, true
	case (head == "blocked" || head == "waiting") && hasList, slices.Contains([]string{"ready", "done", "active", "closed"}, head) && !hasList:
		return kindByName(head), true
	default:
		return 0, false
	}
}

// kindByName is the kind a name stands for; callers pass only names kindOfHead
// accepted, so the loop always finds it, and Kind(0) answers anything else.
func kindByName(name string) Kind {
	for k := range Kind(len(kindNames)) {
		if kindNames[k] == name {
			return k
		}
	}
	return 0
}

// validate refuses statuses the evaluator cannot produce.
func (s Status) validate() error {
	if int(s.Kind) >= len(kindNames) {
		return fmt.Errorf("%w: unknown kind %d", ErrInvalidSnapshot, s.Kind)
	}
	wantList := s.Kind == Blocked || s.Kind == Waiting
	mayList := wantList || s.Kind == Active
	if (wantList && len(s.Open) == 0) || (!mayList && len(s.Open) > 0) {
		return fmt.Errorf("%w: %s with %d open items", ErrInvalidSnapshot, s.Kind, len(s.Open))
	}
	if err := s.validateFinished(); err != nil {
		return err
	}
	return validateOpen(s.Open)
}

// validateFinished checks finished/partial consistency and closure provenance:
// only Done carries a bounded, sorted, unique list of valid closer IDs.
func (s Status) validateFinished() error {
	if s.Partial && (s.Kind != Active || !s.Finished) {
		return fmt.Errorf("%w: partial outside a finished active node", ErrInvalidSnapshot)
	}
	if s.Kind == Done && !s.Finished {
		return fmt.Errorf("%w: done without its finished bit", ErrInvalidSnapshot)
	}
	return s.validateClosedBy()
}

func (s Status) validateClosedBy() error {
	if len(s.ClosedBy) == 0 {
		return nil
	}
	if s.Kind != Done || len(s.ClosedBy) > MaxNodes {
		return fmt.Errorf("%w: closure outside done or over %d closers", ErrInvalidSnapshot, MaxNodes)
	}
	for i := 0; i < len(s.ClosedBy); i++ {
		if !validID(s.ClosedBy[i]) {
			return fmt.Errorf("%w: bad closer ID %q", ErrInvalidSnapshot, s.ClosedBy[i])
		}
		if i > 0 && natCompare(s.ClosedBy[i-1], s.ClosedBy[i]) >= 0 {
			return fmt.Errorf("%w: closer IDs must be sorted and unique", ErrInvalidSnapshot)
		}
	}
	return nil
}

func validateOpen(open []string) error {
	for i := 0; i < len(open); i++ {
		if open[i] == "" || strings.ContainsAny(open[i], ",+") {
			return fmt.Errorf("%w: bad open item %q", ErrInvalidSnapshot, open[i])
		}
	}
	return nil
}

// evaluate computes the status of n from its own attributes and the finished
// bits of its dependencies, including direct closure by declared done nodes.
func evaluate(n *Node, nodes map[string]*Node, closedBy map[string][]string) Status {
	if n.State.Closed() {
		return Status{Kind: Closed}
	}
	st := Status{Finished: n.State.Finished()}
	if n.State == StateDone {
		st.Kind = Done
		return st
	}
	if len(closedBy[n.ID]) > 0 {
		return Status{Kind: Done, Finished: true, ClosedBy: closedBy[n.ID]}
	}
	open := openDeps(n, nodes, closedBy)
	switch {
	case len(n.Needs) > 0:
		st.Kind, st.Open = Waiting, sortedKeys(n.Needs)
	case n.State == StateInProgress || n.State == StateDonePartial:
		st.Kind, st.Open, st.Partial = Active, open, n.State == StateDonePartial
	case len(open) > 0:
		st.Kind, st.Open = Blocked, open
	default:
		st.Kind = Ready
	}
	return st
}

func openDeps(n *Node, nodes map[string]*Node, closedBy map[string][]string) []string {
	var open []string
	for i := 0; i < len(n.Deps); i++ {
		dep := nodes[n.Deps[i]]
		if !dep.State.Finished() && !dep.State.Closed() && len(closedBy[n.Deps[i]]) == 0 {
			open = append(open, n.Deps[i])
		}
	}
	slices.Sort(open)
	return open
}

// closers derives direct closure in one bounded pass over declared done nodes
// and their normalized ref sets. Derived done nodes never propagate closure,
// so cycles cannot sustain themselves when a declared closer reopens.
func (g *Graph) closers() map[string][]string {
	closedBy := make(map[string][]string)
	for id, n := range g.nodes {
		if n.State != StateDone {
			continue
		}
		for _, follower := range refList(n, ClosesList) {
			if target, ok := g.nodes[follower]; ok && target.State != StateDone && !target.State.Closed() {
				closedBy[follower] = append(closedBy[follower], id)
			}
		}
	}
	for _, ids := range closedBy {
		slices.SortFunc(ids, natCompare)
	}
	return closedBy
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
