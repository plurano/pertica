// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica_test

import (
	"fmt"

	"github.com/plurano/pertica"
)

func Example() {
	g, err := pertica.New([]pertica.Node{
		{ID: "schema", State: pertica.StateInProgress},
		{ID: "api", State: pertica.StatePlanned, Deps: []string{"schema"}},
		{ID: "docs", State: pertica.StateIdea, Deps: []string{"api"}},
		{ID: "logo", State: pertica.StateIdea},
	}, pertica.Options{})
	if err != nil {
		panic(err)
	}
	res, err := g.Step(
		pertica.Event{Kind: pertica.EventState, Node: "schema", State: pertica.StateDone},
		pertica.Event{Kind: pertica.EventNeedOpen, Node: "api", Need: "decision:auth", Text: "token or session?"},
	)
	if err != nil {
		panic(err)
	}
	for _, c := range res.Changes {
		fmt.Printf("%s: %s -> %s\n", c.ID, c.From, c.To)
	}
	fmt.Printf("evaluated %d of %d nodes\n", res.Evaluated, res.Total)
	// Output:
	// api: blocked:schema -> waiting:decision:auth
	// schema: active -> done+
	// evaluated 2 of 4 nodes
}
