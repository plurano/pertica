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
	"strconv"
	"strings"

	"github.com/plurano/pertica"
)

// `pertica publish` projects the plan graph onto the forge as a dry run: every
// open, unparked node the plan filter lets through and whose repository it can
// name becomes a planned issue or milestone, compared with a snapshot of the
// forge as create, update or none. It writes nothing, to the forge or the folder.

// Bounds on the files publish reads.
const (
	maxFilterBytes   = 16 << 20
	maxSnapshotBytes = 64 << 20
)

// Planned object kinds and actions.
const (
	kindIssue     = "issue"
	kindMilestone = "milestone"
	actionCreate  = "create"
	actionUpdate  = "update"
	actionNone    = "none"
)

// sourcePrefixes are the node sources that name a repository after the prefix.
var sourcePrefixes = []string{"forge-no-milestone:", "repo-state:"}

// milestoneURL is a source that is a forge milestone's address.
var milestoneURL = regexp.MustCompile(`^https://github\.com/(` + repoPattern + `)/milestone/(\d{1,7})$`)

// kindContainer marks a node whose deps are its members.
const kindContainer = "container"

// plannedObject is one forge object a node projects to.
type plannedObject struct {
	Repo  string `json:"repo"`
	Node  string `json:"node"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Body  string `json:"body"`
	// Milestone is the container node whose milestone the issue joins.
	Milestone string `json:"milestone,omitempty"`
	// BlockedBy are the nodes of the same repository an issue depends on.
	BlockedBy []string `json:"blocked_by"`
	// Follows are the milestones of the same repository a milestone comes after.
	Follows []string `json:"follows"`
	// References are the lines naming dependencies in other repositories.
	References []string `json:"references"`
	Action     string   `json:"action"`
	// Carried is the forge item that already carries the node.
	Carried string `json:"carried,omitempty"`
}

// publishSummary counts the run.
type publishSummary struct {
	Create int `json:"create"`
	Update int `json:"update"`
	None   int `json:"none"`
	// Refused are "<id>: <reason>" for the nodes the filter refuses.
	Refused []string `json:"refused"`
	// Unlisted are the open nodes the filter does not list.
	Unlisted []string `json:"unlisted"`
	Parked   []string `json:"parked"`
	// Unplaced are the nodes whose repository nothing names.
	Unplaced []string `json:"unplaced"`
}

// publishResult is one publish run: the planned objects per repository, in
// file order, and the summary.
type publishResult struct {
	Repos   map[string][]plannedObject `json:"repos"`
	Summary publishSummary             `json:"summary"`
}

// filterEntry is the plan filter's ruling on one node.
type filterEntry struct {
	Publish *bool  `json:"publish"`
	Reason  string `json:"reason"`
}

type planFilter struct {
	Nodes map[string]filterEntry `json:"nodes"`
}

// snapItem is one issue or pull request of the forge snapshot: its number and
// its milestone number, null without one.
type snapItem struct {
	N      *int  `json:"n"`
	M      *int  `json:"m"`
	Closes []int `json:"closes"` // the issues a pull request closes
}

type snapRepo struct {
	Issues     []snapItem `json:"issues"`
	PRs        []snapItem `json:"prs"`
	Milestones []int      `json:"milestones"`
}

// forgeSnapshot is the planning folder's forge-items.json (graph_coverage.py
// collect-forge): when it was read, the repositories it could not read, and the
// open items per repository.
type forgeSnapshot struct {
	At    string              `json:"at"`
	Gaps  []string            `json:"gaps"`
	Repos map[string]snapRepo `json:"repos"`
}

// item returns the snapshot's issue or pull request n of a repository.
func (s forgeSnapshot) item(repo string, n int) (snapItem, bool) {
	r := s.Repos[repo]
	for _, it := range slices.Concat(r.Issues, r.PRs) {
		if *it.N == n {
			return it, true
		}
	}
	return snapItem{}, false
}

// decodeStrict decodes one JSON document with no unknown keys and nothing after it.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

func readFilter(ctx context.Context, path string) (planFilter, error) {
	var f planFilter
	data, err := readBounded(ctx, path, maxFilterBytes)
	if err == nil {
		err = decodeStrict(data, &f)
	}
	if err == nil && f.Nodes == nil {
		err = errors.New(`no "nodes" object`)
	}
	for id, e := range f.Nodes {
		if err == nil && e.Publish == nil {
			err = fmt.Errorf("node %s has no publish true or false", id)
		}
	}
	if err != nil {
		return f, fmt.Errorf("plan filter %s: %w", path, err)
	}
	return f, nil
}

func readSnapshot(ctx context.Context, path string) (forgeSnapshot, error) {
	var s forgeSnapshot
	data, err := readBounded(ctx, path, maxSnapshotBytes)
	if err == nil {
		err = decodeStrict(data, &s)
	}
	if err == nil && s.Repos == nil {
		err = errors.New(`no "repos" object`)
	}
	for repo, r := range s.Repos {
		if err == nil {
			err = checkSnapRepo(repo, r)
		}
	}
	if err != nil {
		return s, fmt.Errorf("forge snapshot %s: %w", path, err)
	}
	return s, nil
}

func checkSnapRepo(repo string, r snapRepo) error {
	if !repoName.MatchString(repo) {
		return fmt.Errorf("%q is not owner/repo", repo)
	}
	for _, it := range slices.Concat(r.Issues, r.PRs) {
		if it.N == nil || *it.N <= 0 || (it.M != nil && *it.M <= 0) {
			return fmt.Errorf("%s: an item needs a number n above 0 and a milestone m above 0 or null", repo)
		}
	}
	for _, m := range r.Milestones {
		if m <= 0 {
			return fmt.Errorf("%s: milestone %d", repo, m)
		}
	}
	return nil
}

// sourceRepo reads the repository, and a milestone number, a node's source
// names: a milestone address, or forge-no-milestone: or repo-state: with
// owner/repo. Any other source (ledger:, free text) names none.
func sourceRepo(fields map[string]any) (string, int) {
	source := text(fields["source"])
	if m := milestoneURL.FindStringSubmatch(source); m != nil {
		if milestone, err := strconv.Atoi(m[2]); err == nil && milestone > 0 {
			return m[1], milestone
		}
	}
	for _, prefix := range sourcePrefixes {
		if repo, ok := strings.CutPrefix(source, prefix); ok && repoName.MatchString(repo) {
			return repo, 0
		}
	}
	return "", 0
}

// text is a field's string value, "" for any other value.
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// publishTarget is a node publish plans, with what the planning reads.
type publishTarget struct {
	node      pertica.Node
	repo      string
	milestone int // the milestone number the source names, 0 without one
	refs      []forgeRef
}

// nodeRepo names a node's repository: its source, an owner/repo#N in its
// issues or forge list, else its group in the repository map.
func nodeRepo(n pertica.Node, repos repoMap) publishTarget {
	p := publishTarget{node: n}
	p.refs = nodeRefs(n, repos, &refSummary{Forms: map[string]int{}})
	if p.repo, p.milestone = sourceRepo(n.Fields); p.repo != "" {
		return p
	}
	named := map[string]bool{}
	for _, r := range p.refs {
		if r.Form == formExplicit || r.Form == formCarry || r.Form == formRefList {
			named[r.Repo] = true
		}
	}
	switch len(named) {
	case 0:
		p.repo = repos.Groups[text(n.Fields["group"])]
	case 1:
		for repo := range named {
			p.repo = repo
		}
	}
	// refs into more than one repository name none of them (the first ref placed a
	// golusoris roll-up in goenvoy): the node stays unplaced until its source names
	// the repository, and no group fallback guesses one
	return p
}

// publishFolder plans the graph of a folder against a filter and a snapshot.
func publishFolder(ctx context.Context, dir string, filter planFilter, snap forgeSnapshot, repos repoMap) (publishResult, error) {
	f := &folder{dir: dir}
	if err := f.loadDag(ctx); err != nil {
		return publishResult{}, err
	}
	g, err := pertica.New(f.nodes, options())
	if err != nil {
		return publishResult{}, err
	}
	res := publishResult{Repos: map[string][]plannedObject{}, Summary: publishSummary{
		Refused: []string{}, Unlisted: []string{}, Parked: []string{}, Unplaced: []string{}}}
	ids := f.order(nil)
	chosen, order := res.choose(g, ids, filter, repos)
	members := containers(g, order, chosen)
	for _, id := range order {
		o := planObject(chosen[id], chosen, members, snap)
		res.Repos[o.Repo] = append(res.Repos[o.Repo], o)
		switch o.Action {
		case actionCreate:
			res.Summary.Create++
		case actionUpdate:
			res.Summary.Update++
		default:
			res.Summary.None++
		}
	}
	return res, ctx.Err()
}

// choose applies the gates in order: done, parked, the filter, a repository.
func (res *publishResult) choose(g *pertica.Graph, ids []string, filter planFilter, repos repoMap) (map[string]publishTarget, []string) {
	chosen, order := map[string]publishTarget{}, []string{}
	for _, id := range ids {
		n, ok := g.Node(id)
		if !ok || n.State == pertica.StateDone || n.State.Closed() {
			continue
		}
		entry, listed := filter.Nodes[id]
		p := nodeRepo(n, repos)
		switch {
		case n.Fields["parked"] == true:
			res.Summary.Parked = append(res.Summary.Parked, id)
		case !listed:
			res.Summary.Unlisted = append(res.Summary.Unlisted, id)
		case !*entry.Publish:
			res.Summary.Refused = append(res.Summary.Refused, id+": "+entry.Reason)
		case p.repo == "":
			res.Summary.Unplaced = append(res.Summary.Unplaced, id)
		default:
			chosen[id], order = p, append(order, id)
		}
	}
	return chosen, order
}

// containers maps each planned member to the planned container node whose
// deps list it.
func containers(g *pertica.Graph, order []string, chosen map[string]publishTarget) map[string]string {
	members := map[string]string{}
	for _, id := range order {
		n, _ := g.Node(id)
		if text(n.Fields["kind"]) != kindContainer {
			continue
		}
		for _, dep := range n.Deps {
			if _, planned := chosen[dep]; planned {
				members[dep] = id
			}
		}
	}
	return members
}

// isMilestone reports whether a node projects to a milestone: a forge
// milestone node (units_from_forge) or a container.
func isMilestone(n pertica.Node) bool {
	return n.Fields["units_from_forge"] == true || text(n.Fields["kind"]) == kindContainer
}

// planObject builds the planned object of one node and its action. A
// container's deps are its members; a milestone's deps in its repository are
// the milestones it follows; an issue's deps in its repository block it. A dep
// in another repository is a reference line.
func planObject(p publishTarget, chosen map[string]publishTarget, members map[string]string, snap forgeSnapshot) plannedObject {
	n := p.node
	title := text(n.Fields["title"])
	o := plannedObject{Repo: p.repo, Node: n.ID, Kind: kindIssue, Title: title,
		BlockedBy: []string{}, Follows: []string{}, References: []string{}}
	o.Kind, o.Milestone = objectKind(p, chosen, members)
	container := text(n.Fields["kind"]) == kindContainer
	for _, dep := range n.Deps {
		d, planned := chosen[dep]
		switch {
		case !planned || container:
		case d.repo != p.repo:
			o.References = append(o.References, fmt.Sprintf("depends on %s: %s %s", d.repo, dep, text(d.node.Fields["title"])))
		case o.Kind == kindMilestone:
			o.Follows = append(o.Follows, dep)
		default:
			o.BlockedBy = append(o.BlockedBy, dep)
		}
	}
	o.Body = body(title, n.Fields[pertica.NoteField], o.References)
	if o.Kind == kindMilestone {
		o.Action, o.Carried = milestoneAction(p, snap)
	} else {
		o.Action, o.Carried = issueAction(o, p, chosen, snap)
	}
	return o
}

// objectKind is what a node projects to: a milestone (a forge milestone node,
// a container, or a node whose source is a milestone address, flag or not), else
// an issue, inside its container's milestone when that container is planned in
// the same repository.
func objectKind(p publishTarget, chosen map[string]publishTarget, members map[string]string) (kind, milestone string) {
	if isMilestone(p.node) || p.milestone > 0 {
		return kindMilestone, ""
	}
	if container, ok := members[p.node.ID]; ok && chosen[container].repo == p.repo {
		return kindIssue, container
	}
	return kindIssue, ""
}

// body is the neutral text of a forge object: title, next and the reference lines.
func body(title string, next any, refs []string) string {
	parts := []string{title}
	if text, ok := next.(string); ok && strings.TrimSpace(text) != "" {
		parts = append(parts, text)
	}
	if len(refs) > 0 {
		parts = append(parts, strings.Join(refs, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

// milestoneAction: a milestone is carried when its source is the address of a
// milestone the snapshot holds.
func milestoneAction(p publishTarget, snap forgeSnapshot) (string, string) {
	if p.milestone > 0 && slices.Contains(snap.Repos[p.repo].Milestones, p.milestone) {
		return actionNone, fmt.Sprintf("%s milestone %d", p.repo, p.milestone)
	}
	return actionCreate, ""
}

// issueAction: an issue is carried when one of its references is an item of
// the snapshot. A carried issue under a container is an update until the item
// sits in the container's milestone.
func issueAction(o plannedObject, p publishTarget, chosen map[string]publishTarget, snap forgeSnapshot) (string, string) {
	for _, r := range p.refs {
		it, ok := snap.item(r.Repo, r.Number)
		switch {
		case !ok:
			continue
		case o.Milestone == "":
			return actionNone, r.String()
		case inMilestone(it, chosen[o.Milestone]) && r.Repo == p.repo:
			return actionNone, r.String()
		}
		return actionUpdate, r.String()
	}
	return actionCreate, ""
}

func inMilestone(it snapItem, container publishTarget) bool {
	return container.milestone > 0 && it.M != nil && *it.M == container.milestone
}

// publishPaths reads the filter, the snapshot and the repository map, then plans.
func publishPaths(ctx context.Context, dir, filterPath, snapPath, reposPath string) (publishResult, error) {
	filter, err := readFilter(ctx, filterPath)
	if err != nil {
		return publishResult{}, err
	}
	snap, err := readSnapshot(ctx, snapPath)
	if err != nil {
		return publishResult{}, err
	}
	repos, err := readRepoMap(ctx, reposPath)
	if err != nil {
		return publishResult{}, err
	}
	return publishFolder(ctx, dir, filter, snap, repos)
}

// publishArgs reads --plan-filter FILE --forge FILE [--repos FILE] [--json].
func publishArgs(rest []string) (filterPath, snapPath, reposPath string, asJSON bool, err error) {
	values := map[string]*string{"--plan-filter": &filterPath, "--forge": &snapPath, "--repos": &reposPath}
	for i := 0; i < len(rest); i++ {
		if rest[i] == "--json" && !asJSON {
			asJSON = true
			continue
		}
		target, ok := values[rest[i]]
		if !ok || *target != "" || i+1 >= len(rest) {
			return "", "", "", false, fmt.Errorf("%w: publish takes --plan-filter FILE --forge FILE [--repos FILE] [--json]", errUsage)
		}
		*target = rest[i+1]
		i++
	}
	if filterPath == "" || snapPath == "" {
		return "", "", "", false, fmt.Errorf("%w: publish needs --plan-filter FILE and --forge FILE", errUsage)
	}
	return filterPath, snapPath, reposPath, asJSON, nil
}

// publishCommand is `pertica publish --dir D --plan-filter FILE --forge FILE
// [--repos FILE] [--json]`; it writes nothing.
func publishCommand(ctx context.Context, dir string, rest []string, _ io.Reader, stdout io.Writer) error {
	filterPath, snapPath, reposPath, asJSON, err := publishArgs(rest)
	if err != nil {
		return err
	}
	res, err := publishPaths(ctx, dir, filterPath, snapPath, reposPath)
	if err != nil {
		return err
	}
	if asJSON {
		data, err := json.Marshal(res)
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(data, '\n'))
		return err
	}
	return writePublish(stdout, res)
}

// writePublish prints the planned objects per repository, then the summary as
// one JSON line prefixed "# ".
func writePublish(out io.Writer, res publishResult) error {
	var lines []string
	repos := make([]string, 0, len(res.Repos))
	for repo := range res.Repos {
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	for _, repo := range repos {
		lines = append(lines, "## "+repo)
		for _, o := range res.Repos[repo] {
			line := fmt.Sprintf("%s %s %s %s", o.Action, o.Kind, o.Node, cut(o.Title, 60))
			if o.Milestone != "" {
				line += " milestone:" + o.Milestone
			}
			if len(o.BlockedBy) > 0 {
				line += " blocked_by:" + strings.Join(o.BlockedBy, ",")
			}
			if o.Carried != "" {
				line += " carried:" + o.Carried
			}
			lines = append(lines, line)
		}
	}
	summary, err := json.Marshal(res.Summary)
	if err != nil {
		return err
	}
	lines = append(lines, "# "+string(summary))
	_, err = io.WriteString(out, strings.Join(lines, "\n")+"\n")
	return err
}
