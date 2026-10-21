// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The entry checks of ev (GA-02, GA-08, F02): a new event is held to rules the
// existing log may break. Each refused case leaves every file as it was.

func checkEvRefused(t *testing.T, dir, want string, lines ...string) {
	t.Helper()
	check := unchangedFiles(t, dir)
	code, _, errOut := execOut(append([]string{"ev", "--dir", dir}, lines...)...)
	if code != 1 || !strings.Contains(errOut, want) {
		t.Fatalf("%q: exit %d, stderr %q, want %q", lines, code, errOut, want)
	}
	check()
}

func checkEvAccepted(t *testing.T, dir string, lines ...string) {
	t.Helper()
	if code, _, errOut := execOut(append([]string{"ev", "--dir", dir}, lines...)...); code != 0 {
		t.Fatalf("%q: exit %d, stderr %q", lines, code, errOut)
	}
}

// GA-02: a field the score reads keeps its type at entry.
func TestEvRefusesBadFieldTypes(t *testing.T) {
	dir := parityFolder(t)
	cases := map[string]string{
		`{"k":"set","node":"A","fields":{"gain":null}}`:                                                                                  "gain may not be null",
		`{"k":"set","node":"A","fields":{"effort":null}}`:                                                                                "effort may not be null",
		`{"k":"set","node":"A","fields":{"units":null}}`:                                                                                 "units may not be null",
		`{"k":"set","node":"A","fields":{"gain":"3"}}`:                                                                                   "gain must be a whole number",
		`{"k":"set","node":"A","fields":{"consumers":"many"}}`:                                                                           "consumers must be a whole number",
		`{"k":"set","node":"A","fields":{"due":"next week"}}`:                                                                            "due must be a date",
		`{"k":"set","node":"A","fields":{"due":"2026-13-01"}}`:                                                                           "due must be a date",
		`{"k":"set","node":"A","fields":{"due":20261101}}`:                                                                               "due must be a date",
		`{"k":"set","node":"A","fields":{"due":null}}`:                                                                                   "due may not be null",
		`{"k":"set","node":"A","fields":{"not_before":"next week"}}`:                                                                     "not_before must be a date",
		`{"k":"set","node":"A","fields":{"not_before":"2026-02-29"}}`:                                                                    "not_before must be a date",
		`{"k":"set","node":"A","fields":{"not_before":20261101}}`:                                                                        "not_before must be a date",
		`{"k":"add","node":{"id":"Q","state":"idea","deps":[],"title":"q","group":"g1","kind":"implementation","gain":null,"effort":2}}`: "gain may not be null",
	}
	for line, want := range cases {
		checkEvRefused(t, dir, want, line)
	}
	checkEvAccepted(t, dir, `{"k":"set","node":"A","fields":{"due":"2026-11-01","gain":4}}`,
		`{"k":"set","node":"B","fields":{"due":"2026-11-01T09:00"}}`,
		`{"k":"set","node":"A","fields":{"not_before":"2026-11-02"}}`)
	if code, out, errOut := execOut("run", "--dir", dir); code != 0 || !strings.HasPrefix(out, "events applied: 3;") {
		t.Fatalf("run: exit %d, %q, %q", code, out, errOut)
	}
}

// GA-08: units_done is held to the units of the node, not only of its event.
func TestEvChecksUnitsOnTheMergedNode(t *testing.T) {
	dir := parityFolder(t)
	checkEvAccepted(t, dir, `{"k":"set","node":"A","fields":{"units":3}}`)
	checkEvRefused(t, dir, "units_done 5 exceeds units 3", `{"k":"set","node":"A","fields":{"units_done":5}}`)
	// Within one call, the later event sees the earlier one.
	checkEvRefused(t, dir, "units_done 4 exceeds units 2",
		`{"k":"set","node":"B","fields":{"units":2}}`, `{"k":"set","node":"B","fields":{"units_done":4}}`)
	checkEvAccepted(t, dir, `{"k":"set","node":"A","fields":{"units_done":3}}`)
	checkEvAccepted(t, dir, `{"k":"set","node":"A","fields":{"units":5,"units_done":5}}`)
}

// F02: done while a dependency is open needs a recorded reason; the log may
// hold such events from before, and folding them stays valid.
func TestEvRefusesDoneWithOpenDeps(t *testing.T) {
	dir := parityFolder(t)
	checkEvRefused(t, dir, "while dependencies are open: A (idea)", `{"k":"state","node":"B","state":"done"}`)
	checkEvRefused(t, dir, "while dependencies are open: A (idea)", `{"k":"state","node":"B","state":"done","override":"  "}`)
	checkEvAccepted(t, dir, `{"k":"state","node":"B","state":"done","override":"shipped with A's schema stubbed"}`)
	// A done in the same call counts for the events after it.
	checkEvAccepted(t, dir, `{"k":"state","node":"A","state":"done"}`, `{"k":"state","node":"D","state":"done"}`)
	if !strings.Contains(string(mustRead(t, filepath.Join(dir, eventsName))), `"override": "shipped with A's schema stubbed"`) {
		t.Fatal("the override reason is not in the log")
	}
	// History written before the rule: N10 done while N2 is open, folded by run.
	appendFile(t, filepath.Join(dir, eventsName), []byte(`{"k":"state","node":"N10","state":"done"}`+"\n"))
	if code, out, errOut := execOut("run", "--dir", dir); code != 0 || !strings.HasPrefix(out, "events applied: 4;") {
		t.Fatalf("run over history with an open dependency: exit %d, %q, %q", code, out, errOut)
	}
}
