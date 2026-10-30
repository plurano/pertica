// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/plurano/pertica"
)

// statusDoc is the document `pertica status --json` prints: the full-pass
// status of the graph in program-dag.json, for readers that would otherwise
// recompute it.
type statusDoc struct {
	// Applied is the events folded into program-dag.json so far (dag-status.json).
	Applied int `json:"applied"`
	// Pending is the events in the log not folded yet; the statuses do not include them.
	Pending int `json:"pending"`
	// Archived is the events moved to dag-events.archive segments.
	Archived int `json:"archived"`
	// ArchivedBytes is the byte total of the dag-events.archive segments.
	ArchivedBytes int          `json:"archived_bytes"`
	Nodes         []nodeStatus `json:"nodes"`
	// Totals counts the nodes per status kind.
	Totals map[string]int `json:"totals"`
}

// nodeStatus is one node of the status document.
type nodeStatus struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Successor string `json:"successor,omitempty"`
	// Status is the tagged text form, as in dag-status.json: "blocked:A", "done+".
	Status string `json:"status"`
	// Kind is ready, blocked, waiting, active, done or closed.
	Kind string `json:"kind"`
	// Finished satisfies dependents, including closure by a declared done node.
	Finished bool `json:"finished"`
	// ClosedBy lists declared done closers in natural order, when derived closed.
	ClosedBy []string `json:"closed_by,omitempty"`
	// Open lists what the status names: the unfinished dependencies of a blocked
	// or active node, the open needs of a waiting node; empty otherwise.
	Open []string `json:"open"`
	// Reach counts open nodes this one unblocks or closes, transitively. Declared
	// and derived done followers are neither counted nor passed through.
	Reach int `json:"reach"`
}

// statusFolder computes the status document of a folder. It reads with the
// same reader as run and writes nothing.
func statusFolder(ctx context.Context, dir string) (doc statusDoc, err error) {
	err = withLock(ctx, dir, false, func() error {
		doc, err = statusLocked(ctx, dir)
		return err
	})
	return doc, err
}

func statusLocked(ctx context.Context, dir string) (statusDoc, error) {
	f, err := loadFolder(ctx, dir)
	if err != nil {
		return statusDoc{}, err
	}
	pending, err := f.fresh()
	if err != nil {
		return statusDoc{}, err
	}
	g, err := pertica.New(f.nodes, options())
	if err != nil {
		return statusDoc{}, err
	}
	reach := g.Reach()
	archived, archivedBytes := f.archiveTotals()
	doc := statusDoc{Applied: f.applied, Pending: len(pending), Archived: archived, ArchivedBytes: archivedBytes,
		Nodes: make([]nodeStatus, 0, g.Len()), Totals: countKinds(g.Snapshot())}
	for _, id := range f.order(nil) {
		st, _ := g.Status(id)
		node, _ := g.Node(id)
		open := st.Open
		if open == nil {
			open = []string{}
		}
		doc.Nodes = append(doc.Nodes, nodeStatus{
			ID:        id,
			State:     string(node.State),
			Successor: node.Successor,
			Status:    st.String(),
			Kind:      st.Kind.String(),
			Finished:  st.Finished,
			ClosedBy:  st.ClosedBy,
			Open:      open,
			Reach:     len(reach[id]),
		})
	}
	return doc, ctx.Err()
}

func writeStatus(out io.Writer, doc statusDoc) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	return nil
}
