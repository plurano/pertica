// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func slackNode(id, state string, effort any, deps []string, extra map[string]any) map[string]any {
	n := map[string]any{"id": id, "group": "g", "kind": "implementation", "state": state, "title": id, "next": "",
		"deps": deps, "gain": 3}
	if effort != nil {
		n["effort"] = effort
	}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

func slackDir(t *testing.T, nodes ...map[string]any) string {
	t.Helper()
	if nodes == nil {
		nodes = []map[string]any{}
	}
	dir := t.TempDir()
	data, err := json.Marshal(map[string]any{"id": "f", "title": "f", "groups": map[string]any{}, "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, dagName), data)
	return dir
}

func runSlack(t *testing.T, nodes ...map[string]any) slackResult {
	t.Helper()
	res, err := slackFolder(context.Background(), slackDir(t, nodes...))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func slackRowOf(t *testing.T, res slackResult, id string) slackRow {
	t.Helper()
	for _, r := range res.Rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no row for %s in %+v", id, res.Rows)
	return slackRow{}
}

func rowIDs(res slackResult) []string {
	ids := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestSlackChainIsCritical(t *testing.T) {
	res := runSlack(t,
		slackNode("A", "idea", 2, []string{}, nil),
		slackNode("B", "planned", 3, []string{"A"}, nil),
		slackNode("C", "in progress", 4, []string{"B"}, nil))
	for _, id := range []string{"A", "B", "C"} {
		if r := slackRowOf(t, res, id); r.Slack != 0 || !r.Critical {
			t.Errorf("%s: %+v", id, r)
		}
	}
	if c := slackRowOf(t, res, "C"); c.Earliest != 5 || c.Latest != 5 {
		t.Errorf("C starts at %v/%v, want 5", c.Earliest, c.Latest)
	}
	if res.Length != 9 || !slices.Equal(res.Chain, []string{"A", "B", "C"}) {
		t.Fatalf("length %v chain %v, want 9 [A B C]", res.Length, res.Chain)
	}
}

// TestSlackDiamond: S feeds a long arm (5) and a short arm (2) that join in T;
// the short arm can slip by the difference.
func TestSlackDiamond(t *testing.T) {
	res := runSlack(t,
		slackNode("S", "idea", 1, []string{}, nil),
		slackNode("Long", "idea", 5, []string{"S"}, nil),
		slackNode("Short", "idea", 2, []string{"S"}, nil),
		slackNode("T", "idea", 1, []string{"Long", "Short"}, nil))
	if r := slackRowOf(t, res, "Short"); r.Slack != 3 || r.Critical || r.Earliest != 1 || r.Latest != 4 {
		t.Fatalf("Short: %+v, want slack 3", r)
	}
	if res.Length != 7 || !slices.Equal(res.Chain, []string{"S", "Long", "T"}) {
		t.Fatalf("length %v chain %v", res.Length, res.Chain)
	}
}

func TestSlackDoneDependencyDropsOut(t *testing.T) {
	res := runSlack(t,
		slackNode("A", "done", 5, []string{}, nil),
		slackNode("B", "idea", 2, []string{"A"}, nil))
	if !slices.Equal(rowIDs(res), []string{"B"}) || slackRowOf(t, res, "B").Earliest != 0 || res.Length != 2 {
		t.Fatalf("rows %v length %v", rowIDs(res), res.Length)
	}
}

// TestSlackParkedBlocksItsDependents: a parked node is not scheduled, nor is
// any open node that waits on it, directly or through another.
func TestSlackParkedBlocksItsDependents(t *testing.T) {
	res := runSlack(t,
		slackNode("P", "idea", 2, []string{}, map[string]any{"parked": true}),
		slackNode("Q", "idea", 2, []string{"P"}, nil),
		slackNode("R", "idea", 2, []string{"Q"}, nil),
		slackNode("F", "idea", 3, []string{}, nil))
	if !slices.Equal(rowIDs(res), []string{"F"}) || res.Length != 3 {
		t.Fatalf("rows %v length %v", rowIDs(res), res.Length)
	}
	if !slices.Equal(res.Blocked, []string{"Q by P", "R by Q"}) {
		t.Fatalf("blocked %v", res.Blocked)
	}
}

func TestSlackDepOutsideGraphIsRefused(t *testing.T) {
	res := runSlack(t,
		slackNode("A", "idea", 2, []string{}, nil),
		slackNode("X", "idea", 2, []string{"A", "ZZ"}, nil),
		slackNode("Y", "idea", 2, []string{"X"}, nil))
	if !slices.Equal(res.Refused, []string{"X: dep ZZ is not in the graph"}) {
		t.Fatalf("refused %v", res.Refused)
	}
	if !slices.Equal(rowIDs(res), []string{"A"}) || !slices.Equal(res.Blocked, []string{"Y by X"}) {
		t.Fatalf("rows %v blocked %v", rowIDs(res), res.Blocked)
	}
}

func TestSlackEmptyGraph(t *testing.T) {
	res := runSlack(t)
	if res.Length != 0 || len(res.Rows) != 0 || len(res.Chain) != 0 {
		t.Fatalf("%+v", res)
	}
	if code, out, errOut := execOut("slack", "--dir", slackDir(t)); code != 0 || !strings.Contains(out, "length 0") {
		t.Fatalf("exit %d, out %q, stderr %q", code, out, errOut)
	}
}

func TestSlackCycleIsRefused(t *testing.T) {
	dir := slackDir(t,
		slackNode("A", "idea", 2, []string{"B"}, nil),
		slackNode("B", "idea", 2, []string{"A"}, nil))
	if _, err := slackFolder(context.Background(), dir); err == nil {
		t.Fatal("a cycle was accepted")
	}
	if code, _, errOut := execOut("slack", "--dir", dir); code != 1 || !strings.Contains(errOut, "cycle") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
}

// TestSlackHelpsIsNoEdge: B helps A; were that an edge, the length would double.
func TestSlackHelpsIsNoEdge(t *testing.T) {
	res := runSlack(t,
		slackNode("A", "idea", 2, []string{}, nil),
		slackNode("B", "idea", 2, []string{}, map[string]any{"helps": []string{"A"}}))
	if res.Length != 2 || slackRowOf(t, res, "A").Earliest != 0 || slackRowOf(t, res, "B").Earliest != 0 {
		t.Fatalf("length %v rows %+v", res.Length, res.Rows)
	}
}

// TestSlackDuration: effort, 1 when missing, scaled like the cost term for a
// forge milestone (effort 2, 4 units: 2 * (1 + log2 4) = 6).
func TestSlackDuration(t *testing.T) {
	res := runSlack(t,
		slackNode("A", "idea", nil, []string{}, nil),
		slackNode("M", "idea", 2, []string{"A"}, map[string]any{"units_from_forge": true, "units": 4}))
	if res.Length != 7 || slackRowOf(t, res, "M").Earliest != 1 {
		t.Fatalf("length %v rows %+v", res.Length, res.Rows)
	}
}

// randomDAG is n nodes, each with up to 3 deps on earlier nodes and an effort of 1 to 5.
func randomDAG(n int) []map[string]any {
	r := rand.New(rand.NewPCG(7, 14))
	nodes := make([]map[string]any, n)
	for i := range nodes {
		deps := []string{}
		for k := 0; k < 3 && i > 0; k++ {
			if d := fmt.Sprintf("N%d", r.IntN(i)); !slices.Contains(deps, d) {
				deps = append(deps, d)
			}
		}
		nodes[i] = slackNode(fmt.Sprintf("N%d", i), "idea", 1+r.IntN(5), deps, nil)
	}
	return nodes
}

func TestSlackTenThousandNodes(t *testing.T) {
	dir := slackDir(t, randomDAG(10000)...)
	start := time.Now()
	res, err := slackFolder(context.Background(), dir)
	elapsed := time.Since(start)
	if err != nil || len(res.Rows) != 10000 || res.Length <= 0 || math.IsInf(res.Length, 0) {
		t.Fatalf("rows %d length %v err %v", len(res.Rows), res.Length, err)
	}
	t.Logf("10k nodes in %v, length %v, chain of %d", elapsed, res.Length, len(res.Chain))
	// the 2 s bound is a speed claim about the code; under -race the detector's
	// slowdown is measured instead (2.45 s on a hosted Windows runner, 2026-10-14)
	if !raceDetector && elapsed > 2*time.Second {
		t.Fatalf("10k nodes took %v, more than 2 s", elapsed)
	}
}

func TestSlackCommand(t *testing.T) {
	dir := slackDir(t,
		slackNode("S", "idea", 1, []string{}, nil),
		slackNode("Long", "idea", 5, []string{"S"}, nil),
		slackNode("Short", "idea", 2, []string{"S"}, nil),
		slackNode("T", "idea", 1, []string{"Long", "Short"}, nil))
	code, out, errOut := execOut("slack", "--dir", dir, "2")
	if code != 0 || strings.Count(out, "\n") != 5 || !strings.Contains(out, "length 7") || !strings.Contains(out, "chain S > Long > T") {
		t.Fatalf("text: exit %d, out %q, stderr %q", code, out, errOut)
	}
	code, out, errOut = execOut("slack", "--dir", dir, "--json")
	var doc slackResult
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil || len(doc.Rows) != 4 || doc.Length != 7 {
		t.Fatalf("json: exit %d, out %q, stderr %q", code, out, errOut)
	}
	if code, _, _ = execOut("slack", "--dir", dir, "-1"); code != 2 {
		t.Fatalf("a negative count gave exit %d, want 2", code)
	}
}
