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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/plurano/pertica"
	"github.com/plurano/pertica/plan"
)

// `pertica forge` moves the graph when work lands anywhere in the fleet: it
// reads the issue references of every node (field "issues", free text), asks
// the forge which of those issues are closed, and proposes events. A node
// whose counted issues are all closed becomes done; one with some closed gets
// units and units_done; one with none closed gets nothing. A repository the
// forge answers 404 for, or whose read fails after retries, is skipped and
// reported on stderr (and in the summary's missing or failed fields), leaving
// references into it unchanged instead of failing the run.

// DefaultForgeRepo is the repository a bare #N means when the node names none.
const DefaultForgeRepo = "cordanaLLM/praetor"

// Reference forms, as the summary counts them.
const (
	formExplicit = "owner/repo#N"
	formCarry    = "#N via owner/repo before it"
	formRepo     = "#N via repo field"
	formGroup    = "#N via group"
	formDefault  = "#N via default"
	formRefList  = "forge ref list"
)

// repoPattern is owner/repo as every reader here spells it: a repository name may start with a dot (.github),
// never be . or ..; one pattern, so no reader drifts from the others.
const repoPattern = `[A-Za-z0-9][A-Za-z0-9_.-]*/(?:\.[A-Za-z0-9_-]|[A-Za-z0-9])[A-Za-z0-9_.-]*`

// forgeListItem is one entry of a node's forge ref list: owner/repo#N, nothing else.
var forgeListItem = regexp.MustCompile(`^(` + repoPattern + `)#(\d{1,7})$`)

// Bounds on what one forge run reads.
const (
	maxRefsPerNode  = 64
	maxForgeRepos   = 128 // every fleet repository a node can name (72 on 2026-10-14)
	maxForgeWorkers = 4
	maxReposBytes   = 1 << 20
	forgeRunTimeout = 5 * time.Minute
)

// softWords make every reference of their segment not count: the issue is
// related work, a decision record or covers part of the node only.
var softWords = regexp.MustCompile(`(?i)\b(none|related|partial|only|covers|decision)\b`)

// refPattern finds owner/repo#N and bare #N; a # glued to a word ("W2#3") or
// to a path is not a reference.
var refPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./#-])(?:([A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*))?#(\d{1,7})\b`)

// repoMention finds an owner/repo named in the text, with or without its own
// #N; a bare #N after it in the same segment belongs to it. The owner is a
// GitHub account name (letters, digits, hyphens), and a name followed by
// another / is a file path ("internal/router/arbiter.go"), not a repository.
var repoMention = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./#-])([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9][A-Za-z0-9_.-]*)`)

// repoName is owner/repo (repoPattern).
var repoName = regexp.MustCompile(`^` + repoPattern + `$`)

// forgeRef is one counted issue reference of a node.
type forgeRef struct {
	Repo   string
	Number int
	Form   string
}

func (r forgeRef) String() string { return fmt.Sprintf("%s#%d", r.Repo, r.Number) }

// repoMap is the --repos file: the repository of a bare #N per group, and the
// default for nodes whose group it does not name.
type repoMap struct {
	Default string            `json:"default"`
	Groups  map[string]string `json:"groups"`
}

func readRepoMap(ctx context.Context, path string) (repoMap, error) {
	m := repoMap{Default: DefaultForgeRepo}
	if path == "" {
		return m, nil
	}
	data, err := readBounded(ctx, path, maxReposBytes)
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("%s: %w", path, err)
	}
	for group, repo := range m.Groups {
		if !repoName.MatchString(repo) {
			return m, fmt.Errorf("%s: group %s: %q is not owner/repo", path, group, repo)
		}
	}
	if !repoName.MatchString(m.Default) {
		return m, fmt.Errorf("%s: default %q is not owner/repo", path, m.Default)
	}
	return m, nil
}

// refSummary counts what the parse saw.
type refSummary struct {
	Forms           map[string]int `json:"forms"`
	Soft            int            `json:"soft"`
	Carried         []string       `json:"carried"`
	NodesWithRefs   int            `json:"nodes_with_refs"`
	NodesTextOnly   int            `json:"nodes_text_only"`
	NodesSoftOnly   int            `json:"nodes_soft_only"`
	UnreadableField int            `json:"issues_field_not_text"`
}

// nodeRefs parses the issues field of a node and adds the entries of its forge
// ref list, the links other tools record (research placement, coverage sync).
// Until 2026-10-14 only the issues field counted, so a node linked through its
// forge list never moved when its items closed.
func nodeRefs(n pertica.Node, repos repoMap, sum *refSummary) []forgeRef {
	text, ok := issuesText(n.Fields["issues"])
	if !ok {
		sum.UnreadableField++
		return nil
	}
	refs := refListRefs(n.Fields["forge"], sum)
	softBefore := sum.Soft
	for _, segment := range strings.FieldsFunc(text, func(r rune) bool { return r == ';' || r == '\n' }) {
		refs = append(refs, segmentRefs(n, segment, repos, sum)...)
	}
	refs = dedupeRefs(refs)
	if len(refs) > maxRefsPerNode {
		refs = refs[:maxRefsPerNode]
	}
	switch {
	case len(refs) > 0:
		sum.NodesWithRefs++
	case sum.Soft > softBefore:
		sum.NodesSoftOnly++
	case strings.TrimSpace(text) != "":
		sum.NodesTextOnly++
	}
	return refs
}

func issuesText(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", true
	case string:
		return x, true
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return "", false
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, "; "), true
	}
	return "", false
}

func segmentRefs(n pertica.Node, segment string, repos repoMap, sum *refSummary) []forgeRef {
	matches := refPattern.FindAllStringSubmatchIndex(segment, maxRefsPerNode)
	if len(matches) == 0 {
		return nil
	}
	if softWords.MatchString(segment) {
		sum.Soft += len(matches)
		return nil
	}
	mentions := repoMention.FindAllStringSubmatchIndex(segment, maxRefsPerNode)
	refs := make([]forgeRef, 0, len(matches))
	for _, m := range matches {
		number := 0
		if _, err := fmt.Sscanf(segment[m[4]:m[5]], "%d", &number); err != nil || number <= 0 {
			continue
		}
		ref := forgeRef{Number: number}
		switch carried := lastMention(segment, mentions, m[4]-1); {
		case m[2] >= 0:
			ref.Repo, ref.Form = segment[m[2]:m[3]], formExplicit
		case carried != "":
			ref.Repo, ref.Form = carried, formCarry
			if line := fmt.Sprintf("%s %s", n.ID, ref); !slices.Contains(sum.Carried, line) {
				sum.Carried = append(sum.Carried, line)
			}
		default:
			ref.Repo, ref.Form = bareRepo(n, repos)
		}
		sum.Forms[ref.Form]++
		refs = append(refs, ref)
	}
	return refs
}

// refListRefs reads a forge ref list, as []string (a loaded graph) or []any
// (decoded JSON): each owner/repo#N entry counts, anything else is skipped.
func refListRefs(v any, sum *refSummary) []forgeRef {
	list, ok := v.([]any)
	if texts, isTexts := v.([]string); isTexts { // the form a loaded graph holds
		list, ok = make([]any, len(texts)), true
		for i, text := range texts {
			list[i] = text
		}
	}
	if !ok {
		return nil
	}
	var refs []forgeRef
	for i := 0; i < len(list) && i < maxRefsPerNode; i++ {
		entry, isText := list[i].(string)
		if !isText {
			continue
		}
		m := forgeListItem.FindStringSubmatch(entry)
		number := 0
		if m == nil {
			continue
		}
		if _, err := fmt.Sscanf(m[2], "%d", &number); err != nil || number <= 0 {
			continue
		}
		sum.Forms[formRefList]++
		refs = append(refs, forgeRef{Repo: m[1], Number: number, Form: formRefList})
	}
	return refs
}

// lastMention is the last owner/repo named before position hash (the # of a
// bare reference) in the segment, or "".
func lastMention(segment string, mentions [][]int, hash int) string {
	last := ""
	for _, mm := range mentions {
		if mm[3] <= hash && !strings.HasPrefix(segment[mm[3]:], "/") {
			last = segment[mm[2]:mm[3]]
		}
	}
	return last
}

// bareRepo resolves a bare #N that no owner/repo before it in its segment
// claims: the node's repo field, its group's repository, else the default.
func bareRepo(n pertica.Node, repos repoMap) (string, string) {
	if repo, ok := n.Fields["repo"].(string); ok && repoName.MatchString(repo) {
		return repo, formRepo
	}
	if group, ok := n.Fields["group"].(string); ok {
		if repo, ok := repos.Groups[group]; ok {
			return repo, formGroup
		}
	}
	return repos.Default, formDefault
}

func dedupeRefs(refs []forgeRef) []forgeRef {
	seen := make(map[string]bool, len(refs))
	out := refs[:0]
	for _, r := range refs {
		if key := strings.ToLower(r.String()); !seen[key] {
			seen[key] = true
			out = append(out, r)
		}
	}
	return out
}

// issueSource answers the state of the given issue and pull request numbers in
// a repository. A failed read is an error, never an empty answer.
type issueSource interface {
	States(ctx context.Context, repo string, numbers []int) (map[int]issueState, error)
}

// issueState is what the forge says of one issue or pull request.
type issueState string

const (
	issueOpen     issueState = "open"
	issueReopened issueState = "reopened" // open again after it was closed
	// issueDone is an issue closed as completed or a merged pull request.
	issueDone issueState = "done"
	// Closed, and not done: these never count toward a node's progress.
	issueNotPlanned issueState = "not_planned"
	issueDuplicate  issueState = "duplicate"
	issueUnmerged   issueState = "unmerged" // a pull request closed without merging
)

// closedNotDone reports a closed issue or pull request that is not done.
func (s issueState) closedNotDone() bool {
	return s == issueNotPlanned || s == issueDuplicate || s == issueUnmerged
}

// forgeResult is one forge run: the proposed events and what the run counted.
type forgeResult struct {
	Events []string   `json:"-"`
	Refs   refSummary `json:"refs"`
	// Repos counts the states returned per repository (referenced numbers found).
	Repos   map[string]int `json:"issues_read_per_repo"`
	Done    int            `json:"proposed_done"`
	Partial int            `json:"proposed_units"`
	Notes   int            `json:"proposed_notes"`
	// NotesKept counts notes not proposed because the node already carries them.
	NotesKept int `json:"notes_already_there"`
	Already   int `json:"already_done"`
	// ClosedNotDone counts the references closed without being done, by
	// state: not_planned, duplicate, unmerged.
	ClosedNotDone map[string]int `json:"closed_not_done"`
	// Reopened counts the references reopened on a node that is done.
	Reopened int `json:"reopened_on_done"`
	// Held counts the nodes whose references are all done while a dependency
	// is open: ev refuses done for them, so the forge proposes a note.
	Held    int      `json:"done_held_by_deps"`
	Unknown []string `json:"unknown_issues"`
	Missing []string `json:"missing"`
	// Failed holds repositories whose read still failed after retries, named and skipped.
	Failed        []string          `json:"failed"`
	FailedErr     map[string]string `json:"-"`
	FailedReasons map[string]string `json:"failed_reasons"`
	// doneNow holds the nodes this run proposes done, for later nodes'
	// dependencies: the events are appended in this order.
	doneNow map[string]bool
}

// forgeFolder computes the events for a folder, against the graph with the
// pending events of the log folded in.
func forgeFolder(ctx context.Context, dir string, repos repoMap, source issueSource) (forgeResult, error) {
	f, err := loadFolder(ctx, dir)
	if err != nil {
		return forgeResult{}, err
	}
	g, err := pendingGraph(f)
	if err != nil {
		return forgeResult{}, err
	}
	pending, err := f.fresh()
	if err != nil {
		return forgeResult{}, err
	}
	res := forgeResult{
		Refs:          refSummary{Forms: map[string]int{}},
		Repos:         map[string]int{},
		ClosedNotDone: map[string]int{},
		doneNow:       map[string]bool{},
		Missing:       []string{},
		Failed:        []string{},
		FailedErr:     map[string]string{},
		FailedReasons: map[string]string{},
	}
	ids, byNode := f.order(pending), make(map[string][]forgeRef)
	for _, id := range ids {
		if n, ok := g.Node(id); ok {
			byNode[id] = nodeRefs(n, repos, &res.Refs)
		}
	}
	states, missing, failed, err := fetchStates(ctx, source, byNode, res.Repos)
	if err != nil {
		return forgeResult{}, err
	}
	res.Missing = missing
	res.recordFailed(failed)
	for _, id := range ids {
		n, ok := g.Node(id)
		if ok && len(byNode[id]) > 0 {
			res.propose(g, n, byNode[id], states)
		}
	}
	return res, nil
}

// recordFailed names each failed repository in the summary, with its error for stderr.
func (res *forgeResult) recordFailed(failed []repoFailure) {
	if res.FailedReasons == nil {
		res.FailedReasons = map[string]string{}
	}
	for _, f := range failed {
		res.Failed = append(res.Failed, f.Repo)
		res.FailedErr[f.Repo] = f.Err
		res.FailedReasons[f.Repo] = f.Class
	}
}

// repoFailure is a repository whose read failed after retries, with the error.
type repoFailure struct {
	Repo  string
	Err   string
	Class string
}

// reposByNode returns the repositories the references name, sorted, once each.
func reposByNode(byNode map[string][]forgeRef) []string {
	var repos []string
	for _, refs := range byNode {
		for _, r := range refs {
			if !slices.Contains(repos, r.Repo) {
				repos = append(repos, r.Repo)
			}
		}
	}
	slices.Sort(repos)
	return repos
}

// fetchStates reads each repository the references name once. A repository
// returning errRepoNotFound (a 404 on the first page) is left out of states
// and returned in missing. Any other error skips the repository and returns it
// in failed; when failures leave no repository read, fetchStates returns an
// error, so a run never passes with nothing read.
func fetchStates(ctx context.Context, source issueSource, byNode map[string][]forgeRef, counts map[string]int) (map[string]map[int]issueState, []string, []repoFailure, error) {
	repos := reposByNode(byNode)
	if len(repos) > maxForgeRepos {
		return nil, nil, nil, fmt.Errorf("references name %d repositories, at most %d", len(repos), maxForgeRepos)
	}
	ctx, cancel := context.WithTimeout(ctx, forgeRunTimeout)
	defer cancel()
	numbers := numbersByRepo(byNode, repos)
	reads := fetchRepoPool(ctx, source, repos, numbers)
	states := make(map[string]map[int]issueState, len(repos))
	missing := make([]string, 0)
	var failed []repoFailure
	var firstErr error
	for i, repo := range repos {
		got, err := reads[i].states, reads[i].err
		if err != nil {
			if reads[i].class != failureRunDeadline && errors.Is(err, errRepoNotFound) {
				missing = append(missing, repo)
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			failed = append(failed, repoFailure{Repo: repo, Err: err.Error(), Class: reads[i].class})
			continue
		}
		states[repo], counts[repo] = got, len(got)
	}
	if len(failed) > 0 && len(states) == 0 {
		return nil, nil, nil, fmt.Errorf("forge: every repository failed: %w", firstErr)
	}
	return states, missing, failed, nil
}

func numbersByRepo(byNode map[string][]forgeRef, repos []string) [][]int {
	byRepo := make(map[string][]int, len(repos))
	for _, refs := range byNode {
		for _, r := range refs {
			byRepo[r.Repo] = append(byRepo[r.Repo], r.Number)
		}
	}
	numbers := make([][]int, len(repos))
	for i, repo := range repos {
		nums := byRepo[repo]
		slices.Sort(nums)
		numbers[i] = slices.Compact(nums)
	}
	return numbers
}

type repoRead struct {
	states map[int]issueState
	err    error
	class  string
}

// Workers own distinct result slots. The collector alone writes repository
// counts, failures and states, in the sorted input order after all workers exit.
func fetchRepoPool(ctx context.Context, source issueSource, repos []string, numbers [][]int) []repoRead {
	reads := make([]repoRead, len(repos))
	jobs := make(chan int, len(repos))
	for i := 0; i < len(repos); i++ {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for worker := 0; worker < min(maxForgeWorkers, len(repos)); worker++ {
		workers.Go(func() {
			for job := 0; job < len(repos); job++ {
				i, ok := <-jobs
				if !ok {
					return
				}
				reads[i] = readRepo(ctx, source, repos[i], numbers[i])
			}
		})
	}
	workers.Wait()
	return reads
}

func readRepo(ctx context.Context, source issueSource, repo string, numbers []int) repoRead {
	if err := ctx.Err(); err != nil {
		return repoRead{err: err, class: failureRunDeadline}
	}
	states, err := source.States(ctx, repo, numbers)
	if err == nil {
		return repoRead{states: states}
	}
	// A read cut by the run deadline counts as run-deadline, whatever layer saw it
	// first; an error of its own (a status, a decode) keeps its class.
	if runErr := ctx.Err(); runErr != nil && errors.Is(err, runErr) {
		return repoRead{err: err, class: failureRunDeadline}
	}
	return repoRead{err: err, class: failureClass(err)}
}

// propose adds the events a node's issue states call for.
func (res *forgeResult) propose(g *pertica.Graph, n pertica.Node, refs []forgeRef, states map[string]map[int]issueState) {
	if n.State == pertica.StateDone || n.State.Closed() {
		res.Already++
		if n.State == pertica.StateDone {
			res.reopened(n, refs, states)
		}
		return
	}
	closed, notDone, ok := res.sortRefs(n, refs, states)
	if !ok {
		return
	}
	if len(notDone) > 0 {
		res.addNote(n, "forge: closed, not done: "+strings.Join(notDone, ", "))
	}
	switch {
	case len(closed) == len(refs):
		res.done(g, n, closed)
	case len(closed) > 0:
		res.partial(n, len(refs), len(closed))
	}
}

// sortRefs splits a node's references into the done ones and those closed
// without being done (with their state); false when one is not in its
// repository's listing or belongs to a missing repository.
func (res *forgeResult) sortRefs(n pertica.Node, refs []forgeRef, states map[string]map[int]issueState) (closed, notDone []string, ok bool) {
	for _, r := range refs {
		repoStates, ok := states[r.Repo]
		if !ok {
			return nil, nil, false
		}
		state, ok := repoStates[r.Number]
		switch {
		case !ok:
			res.Unknown = append(res.Unknown, fmt.Sprintf("%s %s", n.ID, r))
			return nil, nil, false
		case state == issueDone:
			closed = append(closed, r.String())
		case state.closedNotDone():
			notDone = append(notDone, fmt.Sprintf("%s (%s)", r, state))
			res.ClosedNotDone[string(state)]++
		}
	}
	return closed, notDone, true
}

// done proposes state done when every dependency is finished, or is proposed
// done earlier in this run; otherwise a note, since ev refuses done while a
// dependency is open.
func (res *forgeResult) done(g *pertica.Graph, n pertica.Node, closed []string) {
	var open []string
	for _, dep := range n.Deps {
		if d, ok := g.Node(dep); ok && !d.State.Finished() && !res.doneNow[dep] {
			open = append(open, dep)
		}
	}
	if len(open) > 0 {
		res.Held++
		res.addNote(n, fmt.Sprintf("forge: all %d issues done, dependencies open: %s", len(closed), strings.Join(open, ", ")))
		return
	}
	res.add(proposalLine("state", n.ID, "state", "done", "ev", "forge: closed "+strings.Join(closed, ", ")))
	res.Done++
	res.doneNow[n.ID] = true
}

// reopened notes the references reopened on a node that is done: the work it
// records as finished may not be.
func (res *forgeResult) reopened(n pertica.Node, refs []forgeRef, states map[string]map[int]issueState) {
	var again []string
	for _, r := range refs {
		if repoStates, ok := states[r.Repo]; ok && repoStates[r.Number] == issueReopened {
			again = append(again, r.String())
		}
	}
	if len(again) > 0 {
		res.Reopened += len(again)
		res.addNote(n, "forge: reopened on a done node: "+strings.Join(again, ", "))
	}
}

// partial sets units and units_done, unless the node's units mean something
// else (set without coming from the forge, and for another count): then a note.
func (res *forgeResult) partial(n pertica.Node, counted, closed int) {
	units, hasUnits := plan.WholeNumber(n.Fields["units"])
	done, _ := plan.WholeNumber(n.Fields["units_done"])
	fromForge := n.Fields["units_from_forge"] == true
	switch {
	case hasUnits && units == int64(counted) && done == int64(closed):
		return
	case !hasUnits || fromForge || units == int64(counted):
		res.add(setUnitsLine(n.ID, counted, closed))
		res.Partial++
	default:
		res.note(n, counted, closed)
	}
}

// forgeNote is the text of a forge note; forgeNotePattern finds earlier ones
// in the next field, where note events append their text.
const forgeNote = "forge: %d of %d issues closed"

var forgeNotePattern = regexp.MustCompile(`forge: (\d+) of (\d+) issues closed`)

// note proposes a progress note unless the node already says it: a rerun with
// unchanged issue states proposes nothing. The node already says it when its
// next field holds the same text, or when the last forge note there has the
// same counts; a changed count gives a new note.
func (res *forgeResult) note(n pertica.Node, counted, closed int) {
	if all := forgeNotePattern.FindAllStringSubmatch(nextText(n), -1); len(all) > 0 {
		last := all[len(all)-1]
		if last[1] == fmt.Sprint(closed) && last[2] == fmt.Sprint(counted) {
			res.NotesKept++
			return
		}
	}
	res.addNote(n, fmt.Sprintf(forgeNote, closed, counted))
}

// addNote proposes a note unless the node's next field already holds its text.
func (res *forgeResult) addNote(n pertica.Node, text string) {
	if strings.Contains(nextText(n), text) {
		res.NotesKept++
		return
	}
	res.add(proposalLine("note", n.ID, "text", text))
	res.Notes++
}

// nextText is the node's next field, where note events append their text; a
// node without text there has no earlier note.
func nextText(n pertica.Node) string {
	if text, ok := n.Fields[pertica.NoteField].(string); ok {
		return text
	}
	return ""
}

func (res *forgeResult) add(line string) { res.Events = append(res.Events, line) }

// proposalLine renders an event with its keys in order: k, node, then the pairs.
func proposalLine(kind, node string, pairs ...string) string {
	o := object{vals: map[string]json.RawMessage{}}
	o.set("k", mustPlain(kind))
	o.set("node", mustPlain(node))
	for i := 0; i+1 < len(pairs); i += 2 {
		o.set(pairs[i], mustPlain(pairs[i+1]))
	}
	var buf bytes.Buffer
	if err := o.compact(&buf); err != nil {
		return ""
	}
	return buf.String()
}

func setUnitsLine(node string, counted, closed int) string {
	o := object{vals: map[string]json.RawMessage{}}
	o.set("k", mustPlain("set"))
	o.set("node", mustPlain(node))
	o.set("fields", json.RawMessage(fmt.Sprintf(`{"units":%d,"units_done":%d}`, counted, closed)))
	var buf bytes.Buffer
	if err := o.compact(&buf); err != nil {
		return ""
	}
	return buf.String()
}

func mustPlain(s string) json.RawMessage {
	raw, err := encodePlain(s)
	if err != nil {
		return json.RawMessage(`""`)
	}
	return raw
}

// forgeCommand is `pertica forge --dir D [--repos FILE] [--apply]`. It skips
// repositories returning 404 or failing after retries, printing each to stderr
// and listing them in the summary's missing and failed fields.
func forgeCommand(ctx context.Context, dir string, rest []string, _ io.Reader, stdout io.Writer) error {
	reposPath, apply, err := forgeArgs(rest)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeRunTimeout)
	defer cancel()
	repos, err := readRepoMap(ctx, reposPath)
	if err != nil {
		return err
	}
	source, err := newGitHubSource(ctx)
	if err != nil {
		return err
	}
	res, err := forgeFolder(ctx, dir, repos, source)
	if err != nil {
		return err
	}
	for _, repo := range res.Missing {
		if _, err := fmt.Fprintf(commandStderr(ctx), "forge: %s: not found (404), skipped\n", repo); err != nil {
			return fmt.Errorf("write stderr: %w", err)
		}
	}
	for _, repo := range res.Failed {
		if _, err := fmt.Fprintf(commandStderr(ctx), "forge: %s: %s: %s, skipped\n", repo, res.FailedReasons[repo], res.FailedErr[repo]); err != nil {
			return fmt.Errorf("write stderr: %w", err)
		}
	}
	return writeProposals(ctx, stdout, dir, res.Events, res, apply)
}

func forgeArgs(rest []string) (string, bool, error) {
	reposPath, apply := "", false
	for i := 0; i < len(rest); i++ {
		switch {
		case rest[i] == "--apply" && !apply:
			apply = true
		case rest[i] == "--repos" && reposPath == "" && i+1 < len(rest):
			reposPath = rest[i+1]
			i++
		default:
			return "", false, fmt.Errorf("%w: forge takes --repos FILE and --apply", errUsage)
		}
	}
	return reposPath, apply, nil
}

// writeProposals prints the proposed events, one JSON line each, then the
// summary as one JSON line prefixed "# "; with --apply it appends the events
// first. forge and ledger share it.
func writeProposals(ctx context.Context, out io.Writer, dir string, events []string, res any, apply bool) error {
	summary, err := json.Marshal(res)
	if err != nil {
		return err
	}
	if apply && len(events) > 0 {
		if _, err := appendEvents(ctx, dir, events, time.Now()); err != nil {
			return fmt.Errorf("apply: %w", err)
		}
	}
	lines := append(slices.Clone(events), "# "+string(summary))
	if apply {
		lines = append(lines, fmt.Sprintf("# %d event(s) appended", len(events)))
	}
	_, err = io.WriteString(out, strings.Join(lines, "\n")+"\n")
	return err
}

var errNoToken = errors.New("no forge token: set GITHUB_TOKEN or sign in with gh")
