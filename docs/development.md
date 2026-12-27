<!--
SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# Development

`pertica` targets Go 1.27 ([`go.mod`](../go.mod)). See
[`CONTRIBUTING.md`](../CONTRIBUTING.md) for High-Integrity Systems Standard
(HISS) rules and commit conventions, and [`AGENTS.md`](../AGENTS.md) for
repository invariants.

## Build and test

```sh
go build -v ./...
go test ./...
go test -race ./...
```

The test suite ports the reference evaluator's self-test:

- all status transitions and the 12 domain refusals;
- reference lists kept as sorted sets;
- 200 random events where every sparse step equals a full recompute;
- corrupted snapshots caught on the next verified step;
- byte-for-byte parity fixtures under
  [`cmd/pertica/testdata/parity`](../cmd/pertica/testdata/parity) and
  [`cmd/pertica/testdata/realshape`](../cmd/pertica/testdata/realshape).

You can also run the built-in CLI self-test directly:

```sh
go run ./cmd/pertica selftest
```

Benchmark commands and measured numbers live on the
[Performance](performance.md) page.

## Verification gate

Before submitting changes, run the repository verification cascade configured
in [`Makefile`](../Makefile):

```sh
make verify-all
```

This checks context compilation (`praetorctl compile-context --verify`),
caveman register lint, HISS policy and debt-ratchet audit (`praetorctl audit`),
secret scanning, build and race tests.

## Documentation site

The site builds from `docs/` with MkDocs Material using pinned hashes in
`docs/requirements.txt`, plus the link hook in
[`tools/docs/repo_links.py`](../tools/docs/repo_links.py):

```sh
python3 -m venv .cache/site-venv && . .cache/site-venv/bin/activate
pip install --require-hashes -r docs/requirements.txt
python3 -m unittest discover -s tools/docs
mkdocs build --strict
```

The site serves every font, script and diagram itself. The link hook also
removes the header's request to the GitHub API for star and fork counts.
