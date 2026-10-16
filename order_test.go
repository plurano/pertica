// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import (
	"errors"
	"math"
	"slices"
	"testing"
)

func TestNatCompare(t *testing.T) {
	ordered := []string{"1A", "A", "A1", "A1B", "A2", "A10", "B", "N2", "N10", "N10a", "a"}
	shuffled := slices.Clone(ordered)
	slices.Reverse(shuffled)
	slices.SortFunc(shuffled, natCompare)
	if !slices.Equal(shuffled, ordered) {
		t.Fatalf("natural order %v, want %v", shuffled, ordered)
	}
	if natCompare("a01", "a1") == 0 || natCompare("a01", "a1") != -natCompare("a1", "a01") {
		t.Fatal("numerically equal IDs must still order deterministically")
	}
	if NaturalOrder("a01", "a1") != 0 || NaturalOrder("N2", "N10") >= 0 || NaturalOrder("b", "a") <= 0 {
		t.Fatal("NaturalOrder must equal the reference nat key, leading zeros included")
	}
	if natCompare("x", "x") != 0 {
		t.Fatal("an ID must equal itself")
	}
}

func TestReachSkipsDone(t *testing.T) {
	nodes := []Node{mk("A"), mk("B", "A"), mk("C", "B"), mk("D", "A")}
	nodes[1].State = StateDone
	g, err := New(nodes, Options{})
	if err != nil {
		t.Fatal(err)
	}
	reach := g.Reach()
	if !slices.Equal(reach["A"], []string{"D"}) {
		t.Fatalf("A reaches %v, want [D]: a done node is not counted or passed through", reach["A"])
	}
	if !slices.Equal(reach["B"], []string{"C"}) || len(reach["C"]) != 0 {
		t.Fatalf("B reaches %v, C reaches %v", reach["B"], reach["C"])
	}
}

func TestOrder(t *testing.T) {
	g := referenceGraph(t, Options{})
	order, err := g.Order(nil)
	if err != nil {
		t.Fatal(err)
	}
	// A unblocks three nodes, E none: A first; then B (reach 1) before D and E (reach 0).
	if want := []string{"A", "B", "C", "D", "E"}; !slices.Equal(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
	byGain := func(n Node, _ int) float64 {
		if n.ID == "E" {
			return 10
		}
		return 0
	}
	order, err = g.Order(byGain)
	if err != nil || !slices.Equal(order, []string{"E", "A", "B", "C", "D"}) {
		t.Fatalf("scored order %v, %v", order, err)
	}
	if _, err := g.Order(func(Node, int) float64 { return math.NaN() }); !errors.Is(err, ErrInvalidNode) {
		t.Fatalf("NaN score: %v", err)
	}
}

func TestFrontier(t *testing.T) {
	g := referenceGraph(t, Options{})
	front, err := g.Frontier(nil)
	if err != nil || !slices.Equal(front, []string{"A", "E"}) {
		t.Fatalf("frontier %v, %v", front, err)
	}
	mustStep(t, g, `{"k":"state","node":"A","state":"done"}`)
	front, err = g.Frontier(func(n Node, _ int) float64 { return -float64(len(n.ID)) })
	if err != nil || !slices.Equal(front, []string{"B", "D", "E"}) {
		t.Fatalf("frontier after A done %v, %v", front, err)
	}
	empty, err := New(nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if front, err := empty.Frontier(nil); err != nil || len(front) != 0 {
		t.Fatalf("empty frontier %v, %v", front, err)
	}
}
