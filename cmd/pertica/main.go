// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

// Command pertica runs the controller's planning folder on the pertica
// library: it reads program-dag.json, dag-events.jsonl and dag-status.json,
// the files of the reference evaluator dag_sparse.py, and prints the same run
// report, without the plan score column.
//
//	pertica run --dir D               fold new events, re-evaluate sparsely, verify, write
//	pertica ev --dir D JSON...        validate events and append them (stdin when none given)
//	pertica status --dir D --json     print the full-pass status and reach of every node; writes nothing
//	pertica snapshot --dir D          archive the folded event-log prefix
//	pertica archive verify --dir D    verify archived event-log segments against dag-status.json
//	pertica frontier --dir D [N]      the ready nodes ranked by the plan score (N, default 20)
//	pertica waiting --dir D           the open needs of the nodes not done, ranked
//	pertica forge --dir D [--repos F] [--apply]  issue states from the forge as proposed events (404 repositories skipped)
//	pertica slack --dir D [--json] [N]  critical path and slack of the open graph; writes nothing
//	pertica ledger --dir D [--apply]  verified answers of answer-ledger.json as proposed events
//	pertica publish --dir D --plan-filter F --forge F [--repos F] [--json]  the graph as planned forge objects (dry run)
//	pertica selftest                  the reference cases against a temporary folder
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// commandTimeout bounds one command, file I/O included.
const commandTimeout = 10 * time.Minute

// maxStdinBytes bounds the events read from standard input.
const maxStdinBytes = 16 << 20

const usage = `usage:
  pertica run --dir D
  pertica ev --dir D JSON...   (events from stdin, one per line, when none are given)
  pertica status --dir D --json
  pertica snapshot --dir D
  pertica archive verify --dir D
  pertica frontier --dir D [N]
  pertica waiting --dir D
  pertica forge --dir D [--repos FILE] [--apply]
  pertica slack --dir D [--json] [N]
  pertica ledger --dir D [--apply]
  pertica publish --dir D --plan-filter FILE --forge FILE [--repos FILE] [--json]
  pertica selftest
`

// errUsage marks a command line that names no known command or lacks --dir.
var errUsage = errors.New("usage")

type stderrKey struct{}
type sizeWarningsKey struct{}

// withStderr returns ctx with the stderr writer of one command.
func withStderr(ctx context.Context, w io.Writer) context.Context {
	return context.WithValue(ctx, stderrKey{}, w)
}

// withSizeWarnings returns ctx with an empty queue of size warnings, and the queue.
func withSizeWarnings(ctx context.Context) (context.Context, *sizeWarnings) {
	w := &sizeWarnings{seen: make(map[string]bool)}
	return context.WithValue(ctx, sizeWarningsKey{}, w), w
}

// commandStderr returns the stderr writer attached to ctx, or os.Stderr when none is set.
func commandStderr(ctx context.Context) io.Writer {
	if w, ok := ctx.Value(stderrKey{}).(io.Writer); ok && w != nil {
		return w
	}
	return os.Stderr
}

func main() {
	os.Exit(execute(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// execute runs one command and returns the process exit code: 0 done, 1
// refused or failed, 2 usage.
func execute(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	ctx, warnings := withSizeWarnings(withStderr(ctx, stderr))
	err := dispatch(ctx, args, stdin, stdout)
	warnings.flush(stderr)
	if err == nil {
		return 0
	}
	code, text := 1, fmt.Sprintf("pertica: %v\n", err)
	if errors.Is(err, errUsage) {
		code, text = 2, text+usage
	}
	if _, werr := io.WriteString(stderr, text); werr != nil {
		return 1
	}
	return code
}

// handler runs one command on its folder and its remaining arguments.
type handler func(ctx context.Context, dir string, rest []string, stdin io.Reader, stdout io.Writer) error

// handlers maps each command to its handler.
var handlers = map[string]handler{
	"run": func(ctx context.Context, dir string, _ []string, _ io.Reader, stdout io.Writer) error {
		res, err := runFolder(ctx, dir, time.Now())
		if err != nil {
			return err
		}
		return report(stdout, res)
	},
	"ev": evCommand,
	"status": func(ctx context.Context, dir string, _ []string, _ io.Reader, stdout io.Writer) error {
		doc, err := statusFolder(ctx, dir)
		if err != nil {
			return err
		}
		return writeStatus(stdout, doc)
	},
	"snapshot": snapshotCommand,
	"archive":  archiveCommand,
	"frontier": frontierCommand,
	"forge":    forgeCommand,
	"slack":    slackCommand,
	"ledger":   ledgerCommand,
	"publish":  publishCommand,
	"waiting": func(ctx context.Context, dir string, _ []string, _ io.Reader, stdout io.Writer) error {
		r, err := rankFolder(ctx, dir, time.Now())
		if err != nil {
			return err
		}
		return waiting(stdout, r)
	},
	"selftest": func(ctx context.Context, _ string, _ []string, _ io.Reader, stdout io.Writer) error {
		return selftest(ctx, stdout)
	},
}

func dispatch(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	cmd, dir, rest, err := parseArgs(args)
	if err != nil {
		return err
	}
	return handlers[cmd](ctx, dir, rest, stdin, stdout)
}

// frontierCommand runs frontier with its optional count of nodes to show.
func frontierCommand(ctx context.Context, dir string, rest []string, _ io.Reader, stdout io.Writer) error {
	top := defaultFrontier
	if len(rest) == 1 {
		n, err := strconv.Atoi(rest[0])
		if err != nil || n < 0 {
			return fmt.Errorf("%w: frontier takes a count of 0 or more, got %q", errUsage, rest[0])
		}
		top = n
	}
	r, err := rankFolder(ctx, dir, time.Now())
	if err != nil {
		return err
	}
	return frontier(stdout, r, top)
}

// parseArgs splits the command, the --dir value and the remaining arguments.
func parseArgs(args []string) (cmd, dir string, rest []string, err error) {
	if len(args) == 0 {
		return "", "", nil, fmt.Errorf("%w: no command", errUsage)
	}
	cmd = args[0]
	if dir, rest, err = splitDir(args[1:]); err != nil {
		return "", "", nil, err
	}
	if !validArgs(cmd, dir, rest) {
		return "", "", nil, fmt.Errorf("%w: %s", errUsage, strings.Join(args, " "))
	}
	return cmd, dir, rest, nil
}

// argSpec is what one command takes: whether it needs --dir, at most how many
// further arguments (-1: any number), or exactly which ones.
type argSpec struct {
	dir     bool
	maxRest int
	exact   []string
}

var argSpecs = map[string]argSpec{
	"selftest": {dir: false},
	"run":      {dir: true},
	"ev":       {dir: true, maxRest: -1},
	"status":   {dir: true, exact: []string{"--json"}},
	"snapshot": {dir: true},
	"archive":  {dir: true, exact: []string{"verify"}},
	"frontier": {dir: true, maxRest: 1},
	"waiting":  {dir: true},
	"forge":    {dir: true, maxRest: 3},
	"slack":    {dir: true, maxRest: 2},
	"ledger":   {dir: true, maxRest: 1},
	"publish":  {dir: true, maxRest: 7},
}

// validArgs reports whether a command got the arguments it takes.
func validArgs(cmd, dir string, rest []string) bool {
	spec, ok := argSpecs[cmd]
	switch {
	case !ok || spec.dir != (dir != ""):
		return false
	case spec.exact != nil:
		return slices.Equal(rest, spec.exact)
	}
	return spec.maxRest < 0 || len(rest) <= spec.maxRest
}

// splitDir takes the one --dir value out of the arguments.
func splitDir(args []string) (dir string, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		if args[i] != "--dir" {
			rest = append(rest, args[i])
			continue
		}
		if i+1 >= len(args) || dir != "" {
			return "", nil, fmt.Errorf("%w: --dir takes one folder", errUsage)
		}
		dir = args[i+1]
		i++
	}
	return dir, rest, nil
}

func evCommand(ctx context.Context, dir string, lines []string, stdin io.Reader, stdout io.Writer) error {
	if len(lines) == 0 {
		data, err := io.ReadAll(io.LimitReader(stdin, maxStdinBytes+1))
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		if len(data) > maxStdinBytes {
			return fmt.Errorf("stdin exceeds %d bytes", maxStdinBytes)
		}
		lines = nonBlankLines(string(data))
	}
	n, err := appendEvents(ctx, dir, lines, time.Now())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%d event(s) appended\n", n)
	return err
}

func nonBlankLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}
