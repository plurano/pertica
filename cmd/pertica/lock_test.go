// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// GA-01: concurrent writers of one planning folder lost events. These tests
// hold pertica to the lock on dag-events.jsonl.lock, to appends that never
// rewrite the log, to temporary files no two writers share, and to the
// pinned prefix of the folded log (GA-23).

// TestHelperEvProcess is not a test: TestConcurrentWritersAllLand runs the
// test binary again with PERTICA_HELPER_EV set, and this then acts as one
// `pertica ev` process.
func TestHelperEvProcess(t *testing.T) {
	if os.Getenv("PERTICA_HELPER_EV") == "" {
		t.Skip("helper process only")
	}
	var out, errOut bytes.Buffer
	code := execute([]string{"ev", "--dir", os.Getenv("PERTICA_HELPER_DIR"), os.Getenv("PERTICA_HELPER_LINE")},
		strings.NewReader(""), &out, &errOut)
	if code != 0 {
		fmt.Fprint(os.Stderr, errOut.String())
	}
	os.Exit(code)
}

func TestConcurrentWritersAllLand(t *testing.T) {
	dir := parityFolder(t)
	const writers = 24
	var wg sync.WaitGroup
	failures := make(chan string, writers)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i%6) * 3 * time.Millisecond)
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperEvProcess$")
			cmd.Env = append(os.Environ(), "PERTICA_HELPER_EV=1", "PERTICA_HELPER_DIR="+dir,
				fmt.Sprintf(`PERTICA_HELPER_LINE={"k":"note","node":"A","text":"writer %d"}`, i))
			if out, err := cmd.CombinedOutput(); err != nil {
				failures <- fmt.Sprintf("writer %d: %v: %s", i, err, out)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for f := range failures {
		t.Error(f)
	}
	log := string(mustRead(t, filepath.Join(dir, eventsName)))
	for i := range writers {
		if !strings.Contains(log, fmt.Sprintf(`"writer %d"`, i)) {
			t.Errorf("writer %d's event is not in the log", i)
		}
	}
	if code, out, errOut := execOut("run", "--dir", dir); code != 0 || !strings.HasPrefix(out, fmt.Sprintf("events applied: %d;", writers)) {
		t.Fatalf("run: exit %d, %q, %q", code, out, errOut)
	}
}

// withShortLockTimeout lets a test wait for a held lock in under a second.
func withShortLockTimeout(t *testing.T) {
	t.Helper()
	timeout, poll := lockTimeout, lockPoll
	lockTimeout, lockPoll = 300*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { lockTimeout, lockPoll = timeout, poll })
}

func TestHeldLockMakesEvWaitAndFail(t *testing.T) {
	withShortLockTimeout(t)
	dir := parityFolder(t)
	release, err := lockFolder(context.Background(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	check := unchangedFiles(t, dir)
	start := time.Now()
	code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"x"}`)
	if code != 1 || !strings.Contains(errOut, "still locked") || !strings.Contains(errOut, "nothing written") {
		t.Fatalf("ev under a held lock: exit %d, stderr %q", code, errOut)
	}
	if waited := time.Since(start); waited < 250*time.Millisecond {
		t.Fatalf("ev gave up after %s, before the lock timeout", waited)
	}
	if code, _, _ := execOut("run", "--dir", dir); code != 1 {
		t.Fatal("run went ahead under a held lock")
	}
	check()
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"x"}`); code != 0 {
		t.Fatalf("ev after release: %q", errOut)
	}
}

// TestFlockInterop holds the lock with flock(1), as the controller's scripts
// and Python's fcntl.flock do; ev must wait for it.
func TestFlockInterop(t *testing.T) {
	flock, err := exec.LookPath("flock")
	if runtime.GOOS == "windows" || err != nil {
		t.Skip("flock(1) not available here")
	}
	withShortLockTimeout(t)
	dir := parityFolder(t)
	startFlockHolder(t, flock, dir)
	waitUntilLocked(t, dir)
	check := unchangedFiles(t, dir)
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"x"}`); code != 1 || !strings.Contains(errOut, "still locked") {
		t.Fatalf("ev under flock(1): exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := execOut("run", "--dir", dir); code != 1 || !strings.Contains(errOut, "still locked") {
		t.Fatalf("run under flock(1): exit %d, stderr %q", code, errOut)
	}
	check()
}

// TestLockMarkInError keeps the text the controller's dag_sparse.py looks for
// in the binary (PERTICA_LOCK_MARK) in the error ev prints under a held lock.
// Without it, dag_sparse.py holds the lock around ev and run itself, and each
// call waits the full lockTimeout and fails (2026-10-16, 17:41 to 17:59).
func TestLockMarkInError(t *testing.T) {
	const mark = "lock held by another writer"
	if errLocked.Error() != mark {
		t.Fatalf("errLocked is %q, dag_sparse.py looks for %q", errLocked, mark)
	}
	withShortLockTimeout(t)
	dir := parityFolder(t)
	release, err := lockFolder(context.Background(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"x"}`); code != 1 || !strings.Contains(errOut, mark) {
		t.Fatalf("ev under a held lock: exit %d, stderr %q", code, errOut)
	}
}

// TestFreeLockTakenAtOnce runs ev and run with the full 300 s lockTimeout on a
// folder whose lock file exists but nobody holds, as after a released outer
// holder: both take the lock at once. The bound is far below lockTimeout, so a
// lock that waits out its timeout fails here.
func TestFreeLockTakenAtOnce(t *testing.T) {
	if lockTimeout < 10*time.Second {
		t.Fatalf("lockTimeout %s: the test needs the default", lockTimeout)
	}
	dir := parityFolder(t)
	release, err := lockFolder(context.Background(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"free"}`); code != 0 {
		t.Fatalf("ev on a free lock: %q", errOut)
	}
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatalf("run on a free lock: %q", errOut)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("ev and run on a free lock took %s", took)
	}
}

// TestOuterHolderReleasedMidWait holds the lock from another open file, as
// dag_sparse.py's fcntl.flock does, and lets go while ev waits: ev then takes
// the lock and appends, instead of failing or waiting out its timeout.
func TestOuterHolderReleasedMidWait(t *testing.T) {
	timeout, poll := lockTimeout, lockPoll
	lockTimeout, lockPoll = 10*time.Second, 20*time.Millisecond
	t.Cleanup(func() { lockTimeout, lockPoll = timeout, poll })
	dir := parityFolder(t)
	release, err := lockFolder(context.Background(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		released <- release()
	}()
	start := time.Now()
	code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"after the holder"}`)
	took := time.Since(start)
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("ev after the holder let go: exit %d, %q", code, errOut)
	}
	if took < 250*time.Millisecond || took > 5*time.Second {
		t.Fatalf("ev took %s; want the holder's 300 ms, not less and not the timeout", took)
	}
	if !bytes.Contains(mustRead(t, filepath.Join(dir, eventsName)), []byte(`"after the holder"`)) {
		t.Fatal("the event is not in the log")
	}
}

// startFlockHolder runs `flock <lock file> sleep 3` and stops it at cleanup.
func startFlockHolder(t *testing.T, flock, dir string) {
	t.Helper()
	mustWrite(t, filepath.Join(dir, lockName), nil)
	holder := exec.Command(flock, filepath.Join(dir, lockName), "sleep", "3")
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := holder.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Logf("stop flock(1): %v", err)
		}
		if err := holder.Wait(); err != nil {
			t.Logf("flock(1) ended: %v", err)
		}
	})
}

// waitUntilLocked waits, at most two seconds, until another holder has the lock.
func waitUntilLocked(t *testing.T, dir string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		release, err := lockFolder(context.Background(), dir, true)
		if err != nil {
			return
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("flock(1) did not take the lock")
}

// TestEvAppendsInPlace checks that ev appends to the log file itself: a
// handle opened before the append reads the new line through the same file,
// and the earlier bytes stay as they were. (A rewrite and rename would leave
// that handle on the old file, or fail where the old file is open.)
func TestEvAppendsInPlace(t *testing.T) {
	dir := parityFolder(t)
	path := filepath.Join(dir, eventsName)
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"first"}`); code != 0 {
		t.Fatal(errOut)
	}
	prefix := mustRead(t, path)
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(); err != nil {
			t.Error(err)
		}
	})
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"second"}`); code != 0 {
		t.Fatalf("ev with the log open: %q", errOut)
	}
	through, err := io.ReadAll(held)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(through, prefix) || !bytes.Contains(through, []byte(`"second"`)) {
		t.Fatalf("the handle opened before the append does not see it: %q", through)
	}
}

func TestWriteAtomicConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, statusName)
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- writeAtomic(context.Background(), path, []byte(fmt.Sprintf("writer %d", i)))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent writeAtomic: %v", err)
		}
	}
	if got := string(mustRead(t, path)); !strings.HasPrefix(got, "writer ") {
		t.Fatalf("content %q", got)
	}
	if left, err := filepath.Glob(filepath.Join(dir, "*.new")); err != nil || len(left) > 0 {
		t.Fatalf("temporary files left behind: %v (%v)", left, err)
	}
}

func TestChangedPrefixIsRefused(t *testing.T) {
	dir := parityFolder(t)
	appendFile(t, filepath.Join(dir, eventsName), mustRead(t, filepath.Join("testdata", "parity", "batch-1.jsonl")))
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatal(errOut)
	}
	var snap map[string]any
	if err := json.Unmarshal(mustRead(t, filepath.Join(dir, statusName)), &snap); err != nil || snap["applied_sha256"] == nil {
		t.Fatalf("status records no prefix: %v %v", snap, err)
	}
	// Appending keeps the prefix: ev goes on.
	if code, _, errOut := execOut("ev", "--dir", dir, `{"k":"note","node":"A","text":"later"}`); code != 0 {
		t.Fatal(errOut)
	}
	log := filepath.Join(dir, eventsName)
	original := mustRead(t, log)
	// Rewriting history: the second event's evidence changes.
	mustWrite(t, log, bytes.Replace(original, []byte(`"token or session?"`), []byte(`"session"`), 1))
	checkRefusedEverywhere(t, dir)
	mustWrite(t, log, original)
	checkLegacyStatus(t, dir, snap)
}

// checkRefusedEverywhere expects run, ev and status to refuse the folder,
// naming the folded lines, and to write nothing.
func checkRefusedEverywhere(t *testing.T, dir string) {
	t.Helper()
	check := unchangedFiles(t, dir)
	for _, args := range [][]string{{"run", "--dir", dir}, {"ev", "--dir", dir, `{"k":"note","node":"A","text":"x"}`}, {"status", "--dir", dir, "--json"}} {
		if code, _, errOut := execOut(args...); code != 1 || !strings.Contains(errOut, "lines 1 to 5") || !strings.Contains(errOut, "refused") {
			t.Fatalf("%v on a rewritten log: exit %d, stderr %q", args[0], code, errOut)
		}
	}
	check()
}

// checkLegacyStatus writes the status without the pin, as the reference
// writes it: run accepts it and writes the pin.
func checkLegacyStatus(t *testing.T, dir string, snap map[string]any) {
	t.Helper()
	delete(snap, "applied_bytes")
	delete(snap, "applied_sha256")
	legacy, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, statusName), legacy)
	if code, _, errOut := execOut("run", "--dir", dir); code != 0 {
		t.Fatalf("run on a status without the pin: %q", errOut)
	}
	if !bytes.Contains(mustRead(t, filepath.Join(dir, statusName)), []byte(`"applied_sha256"`)) {
		t.Fatal("run did not write the pin")
	}
}
