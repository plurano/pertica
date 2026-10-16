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

// The five status kinds.
const (
	Ready Kind = iota
	Blocked
	Waiting
	Active
	Done
)

var kindNames = [...]string{Ready: "ready", Blocked: "blocked", Waiting: "waiting", Active: "active", Done: "done"}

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
	// Finished is the node's own finished bit (state done or done-partial), the
	// only thing its dependents read.
	Finished bool
	// Partial marks an active node whose state is done-partial: a remainder is open.
	Partial bool
}

// StatusRules names the rules [evaluate] applies. A stored snapshot made under other
// rules is recomputed in full, never resumed: a rule change reaches nodes no event
// touches (2026-10-13, needs first and done-partial as active work).
const StatusRules = "needs-first.v2"

// String returns the text form the reference evaluator stores: "ready",
// "blocked:A,B", "waiting:decision:x", "active", "active ahead:C", "done", with a
// trailing "+" when the node is finished.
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
	if s.Finished {
		b.WriteByte('+')
	}
	return b.String()
}

// Equal reports whether two statuses are the same.
func (s Status) Equal(o Status) bool {
	return s.Kind == o.Kind && s.Finished == o.Finished && s.Partial == o.Partial && slices.Equal(s.Open, o.Open)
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
	case (head == "blocked" || head == "waiting") && hasList, slices.Contains([]string{"ready", "done", "active"}, head) && !hasList:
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

// validateFinished refuses a partial mark outside a finished active node and a done node
// without its finished bit.
func (s Status) validateFinished() error {
	if s.Partial && (s.Kind != Active || !s.Finished) {
		return fmt.Errorf("%w: partial outside a finished active node", ErrInvalidSnapshot)
	}
	if s.Kind == Done && !s.Finished {
		return fmt.Errorf("%w: done without its finished bit", ErrInvalidSnapshot)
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
// bits of its dependencies.
func evaluate(n *Node, nodes map[string]*Node) Status {
	st := Status{Finished: n.State.Finished()}
	if n.State == StateDone {
		st.Kind = Done
		return st
	}
	open := openDeps(n, nodes)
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

func openDeps(n *Node, nodes map[string]*Node) []string {
	var open []string
	for i := 0; i < len(n.Deps); i++ {
		if !nodes[n.Deps[i]].State.Finished() {
			open = append(open, n.Deps[i])
		}
	}
	slices.Sort(open)
	return open
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
