// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/plurano/pertica"
)

func closesFolder(t *testing.T, state string) string {
	t.Helper()
	nodes := []map[string]any{
		ledgerNode("A", "idea", nil, map[string]any{"repo": "example/x"}),
		ledgerNode("R", state, nil, map[string]any{"repo": "example/x", "closes": []string{"F1", "F2", "F3"}}),
		ledgerNode("F1", "idea", nil, map[string]any{"repo": "example/y", "needs": map[string]string{"external:x": "follow-up"}}),
		ledgerNode("F2", "idea", nil, map[string]any{"repo": "example/y"}),
		ledgerNode("F3", "idea", nil, map[string]any{"repo": "example/z", "rank_input": true}),
	}
	for _, n := range nodes {
		delete(n, "answers")
	}
	data, err := json.Marshal(map[string]any{"nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, dagName), data)
	mustWrite(t, filepath.Join(dir, eventsName), nil)
	return dir
}

func TestRankClosesCascade(t *testing.T) {
	dir := closesFolder(t, "idea")
	check := unchangedFiles(t, dir)
	r, err := rankFolder(context.Background(), dir, rankToday(t))
	if err != nil {
		t.Fatal(err)
	}
	ranked := r.ranked(func(rn rankedNode) bool { return rn.node.ID == "A" || rn.node.ID == "R" })
	if !slices.Equal(ranked, []string{"R", "A"}) || r.nodes["R"].reach != 3 || r.nodes["R"].score <= r.nodes["A"].score {
		t.Fatalf("closes must rank R above equal A: %v, R=%+v, A=%+v", ranked, r.nodes["R"], r.nodes["A"])
	}
	check()
}

func TestRankSkipsClosedFollowers(t *testing.T) {
	dir := closesFolder(t, "done")
	check := unchangedFiles(t, dir)
	r, err := rankFolder(context.Background(), dir, rankToday(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"F1", "F2", "F3"} {
		checkRankedClosed(t, r.nodes[id])
	}
	var front, wait bytes.Buffer
	if err := frontier(&front, r, 20); err != nil {
		t.Fatal(err)
	}
	if err := waiting(&wait, r); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(front.String(), "F2") || !strings.Contains(front.String(), "(1 ready; showing 1)") {
		t.Fatalf("closed followers in frontier: %s", front.String())
	}
	if wait.String() != "(0 nodes carry open needs)\n" {
		t.Fatalf("closed followers in waiting: %s", wait.String())
	}
	check()
}

func checkRankedClosed(t *testing.T, rn rankedNode) {
	t.Helper()
	if !rn.done || rn.lifted || rn.status.Kind != pertica.Done || !slices.Equal(rn.status.ClosedBy, []string{"R"}) {
		t.Fatalf("rank must treat %s as done: %+v", rn.node.ID, rn)
	}
}

func TestRankClosesOpenCount(t *testing.T) {
	g, err := pertica.New([]pertica.Node{
		{ID: "R", State: pertica.StateDone, Fields: map[string]any{"closes": []string{"F"}}},
		{ID: "F", State: pertica.StateDonePartial},
		{ID: "A", State: pertica.StateIdea},
	}, options())
	if err != nil {
		t.Fatal(err)
	}
	if got := countOpen(g); got != 1 {
		t.Fatalf("open count %d, want only A", got)
	}
}

// testdata/rank holds two synthetic folders and the stdout of the reference's
// dag_sparse.frontier (counts 20, 3, 0, 100) and dag_sparse.waiting on them,
// with date.today() pinned to the date in today.txt. "classes" covers every
// class, tier inheritance, ties, units_from_forge, reuse, due dates and a
// done-partial dependency; "plain" is the same folder without due dates.
// gen_rank.py wrote them once.

func rankToday(t *testing.T) time.Time {
	t.Helper()
	day, err := time.Parse(time.DateOnly, strings.TrimSpace(string(mustRead(t, filepath.Join("testdata", "rank", "today.txt")))))
	if err != nil {
		t.Fatal(err)
	}
	return day
}

func rankGolden(t *testing.T, name, file string) string {
	t.Helper()
	return string(mustRead(t, filepath.Join("testdata", "rank", name, file)))
}

func TestRankParityWithReference(t *testing.T) {
	today := rankToday(t)
	for _, name := range []string{"classes", "plain"} {
		r, err := rankFolder(context.Background(), filepath.Join("testdata", "rank", name), today)
		if err != nil {
			t.Fatal(err)
		}
		for _, top := range []int{20, 3, 0, 100} {
			var out bytes.Buffer
			if err := frontier(&out, r, top); err != nil {
				t.Fatal(err)
			}
			if want := rankGolden(t, name, fmt.Sprintf("frontier-%d.txt", top)); out.String() != want {
				t.Fatalf("%s frontier %d:\n got:\n%s\nwant:\n%s", name, top, out.String(), want)
			}
		}
		var out bytes.Buffer
		if err := waiting(&out, r); err != nil {
			t.Fatal(err)
		}
		if want := rankGolden(t, name, "waiting.txt"); out.String() != want {
			t.Fatalf("%s waiting:\n got:\n%s\nwant:\n%s", name, out.String(), want)
		}
	}
}

// TestRankCommands runs the commands themselves on the folder without due
// dates, whose output does not depend on the day.
func TestRankCommands(t *testing.T) {
	dir := filepath.Join("testdata", "rank", "plain")
	cases := map[string][]string{
		"frontier-20.txt":  {"frontier", "--dir", dir},
		"frontier-3.txt":   {"frontier", "--dir", dir, "3"},
		"frontier-0.txt":   {"frontier", "--dir", dir, "0"},
		"frontier-100.txt": {"frontier", "--dir", dir, "100"},
		"waiting.txt":      {"waiting", "--dir", dir},
	}
	for file, args := range cases {
		code, out, errOut := execOut(args...)
		if want := rankGolden(t, "plain", file); code != 0 || out != want {
			t.Fatalf("%q: exit %d, stderr %q\n got:\n%s\nwant:\n%s", args, code, errOut, out, want)
		}
	}
}

func TestRankBoundaries(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, dagName), []byte(`{"nodes": []}`))
	if code, out, _ := execOut("frontier", "--dir", dir); code != 0 || out != "(0 ready; showing 0)\n" {
		t.Fatalf("empty frontier: %d %q", code, out)
	}
	if code, out, _ := execOut("waiting", "--dir", dir); code != 0 || out != "(0 nodes carry open needs)\n" {
		t.Fatalf("empty waiting: %d %q", code, out)
	}
	// Like the reference views, the commands read the graph file only: a broken
	// log or snapshot does not stop them, and nothing is written.
	mustWrite(t, filepath.Join(dir, eventsName), []byte("{not json\n"))
	mustWrite(t, filepath.Join(dir, statusName), []byte("{not json"))
	check := unchangedFiles(t, dir)
	if code, _, errOut := execOut("frontier", "--dir", dir); code != 0 {
		t.Fatalf("frontier with a broken log: %q", errOut)
	}
	check()
	// A ready node without gain is not printed when the count is 0; the
	// reference only fails on the rows it prints.
	mustWrite(t, filepath.Join(dir, dagName), []byte(`{"nodes": [{"id": "A", "state": "idea", "deps": [], "effort": 2, "group": "g", "title": "t"}]}`))
	if code, out, _ := execOut("frontier", "--dir", dir, "0"); code != 0 || out != "(1 ready; showing 0)\n" {
		t.Fatalf("count 0 with a gainless node: %d %q", code, out)
	}
}

func TestRankRefuses(t *testing.T) {
	cases := map[string]string{
		"unknown class":        `{"nodes": [{"id": "A", "state": "idea", "deps": [], "class": "luxury"}]}`,
		"class as number":      `{"nodes": [{"id": "A", "state": "idea", "deps": [], "class": 1}]}`,
		"bad due date":         `{"nodes": [{"id": "A", "state": "idea", "deps": [], "due": "next week"}]}`,
		"gain as text":         `{"nodes": [{"id": "A", "state": "idea", "deps": [], "gain": "high"}]}`,
		"printed without gain": `{"nodes": [{"id": "A", "state": "idea", "deps": [], "effort": 2, "group": "g", "title": "t"}]}`,
		"cycle":                `{"nodes": [{"id": "A", "state": "idea", "deps": ["B"]}, {"id": "B", "state": "idea", "deps": ["A"]}]}`,
	}
	for name, graph := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, dagName), []byte(graph))
			if code, out, _ := execOut("frontier", "--dir", dir); code != 1 || out != "" {
				t.Fatalf("frontier: exit %d, out %q", code, out)
			}
		})
	}
	for _, args := range [][]string{
		{"frontier", "--dir", "x", "-1"}, {"frontier", "--dir", "x", "ten"}, {"frontier", "--dir", "x", "1", "2"},
		{"frontier", "5"}, {"waiting", "--dir", "x", "5"}, {"waiting"},
	} {
		if code, _, _ := execOut(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
