// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestEvAppendsInReferenceForm(t *testing.T) {
	dir := parityFolder(t)
	code, out, errOut := execOut("ev", "--dir", dir,
		`{"k":"note","node":"B","text":"x <&>, y: \"q\" ü"}`,
		`{"k":"state","node":"A","state":"done","ts":"2026-01-02T03:04:05"}`)
	if code != 0 || out != "2 event(s) appended\n" {
		t.Fatalf("exit %d, out %q, stderr %q", code, out, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(string(mustRead(t, filepath.Join(dir, eventsName))), "\n"), "\n")
	stamped := regexp.MustCompile(`^\{"k": "note", "node": "B", "text": "x <&>, y: \\"q\\" ü", "ts": "\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d"\}$`)
	if len(lines) != 2 || !stamped.MatchString(lines[0]) {
		t.Fatalf("log %q", lines)
	}
	if lines[1] != `{"k": "state", "node": "A", "state": "done", "ts": "2026-01-02T03:04:05"}` {
		t.Fatalf("an event's own ts must stay: %q", lines[1])
	}
}

func TestEvFromStdin(t *testing.T) {
	dir := parityFolder(t)
	var out, errOut bytes.Buffer
	stdin := strings.NewReader("\n" + `{"k":"state","node":"A","state":"done"}` + "\n\n" + `{"k":"need+","node":"B","need":"decision:x"}` + "\n")
	if code := execute([]string{"ev", "--dir", dir}, stdin, &out, &errOut); code != 0 || out.String() != "2 event(s) appended\n" {
		t.Fatalf("exit %d, out %q, stderr %q", code, out.String(), errOut.String())
	}
	if code := execute([]string{"ev", "--dir", dir}, strings.NewReader(" \n"), &out, &errOut); code != 1 {
		t.Fatalf("ev without events: exit %d", code)
	}
}

func TestEvRefusedAppendsNothing(t *testing.T) {
	cases := map[string]string{
		"unknown node":   `{"k":"state","node":"ZZ","state":"done"}`,
		"cycle":          `{"k":"edge","node":"A","add":["C"]}`,
		"plan scale":     `{"k":"set","node":"A","fields":{"gain":9}}`,
		"not settable":   `{"k":"set","node":"A","fields":{"colour":"red"}}`,
		"unknown kind":   `{"k":"rename","node":"A"}`,
		"not JSON":       `{"k":`,
		"unknown class":  `{"k":"set","node":"A","fields":{"class":"luxury"}}`,
		"unknown goal":   `{"k":"set","node":"A","fields":{"goal":"Z"}}`,
		"duplicate keys": `{"k":"state","node":"A","state":"done","node":"B"}`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			dir := parityFolder(t)
			if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"ok"}`); code != 0 {
				t.Fatal(errOut)
			}
			check := unchangedFiles(t, dir)
			if code, _, _ := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"fine"}`, line); code != 1 {
				t.Fatalf("exit %d", code)
			}
			check()
		})
	}
}

// TestEvSeesPendingEvents checks events against the graph with the log's
// pending events folded in, as the reference does.
func TestEvSeesPendingEvents(t *testing.T) {
	dir := parityFolder(t)
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"add","node":{"id":"Z","group":"g","kind":"k","state":"idea","title":"z","next":"","deps":[],"gain":2,"effort":2}}`); code != 0 {
		t.Fatal(errOut)
	}
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"Z","text":"pending node is known"}`); code != 0 {
		t.Fatal(errOut)
	}
	appendFile(t, filepath.Join(dir, eventsName), []byte(`{"k":"state","node":"QQ","state":"done"}`+"\n"))
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"x"}`); code != 1 || !strings.Contains(errOut, "pending events") {
		t.Fatalf("broken pending log: exit %d, stderr %q", code, errOut)
	}
}
