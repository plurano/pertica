# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Tests of the link hook: python3 -m unittest discover -s tools/docs."""

import unittest

from repo_links import resolve

FORGE = "https://forge.example/owner/name"
PUBLISHED = frozenset({"index.md", "adr/README.md", "adr/0001-first.md", "guide.md"})
KINDS = {
    "docs/adr": "directory",
    "docs/compliance": "directory",
    "docs/compliance/draft.md": "file",
    "internal/config/config.go": "file",
    "internal": "directory",
    "docs/guide.md": "file",
}


def link(value, page="guide.md"):
    """Resolve a link of the sample site as seen from page."""
    return resolve(value, page, "docs", PUBLISHED, KINDS.get, (FORGE, "main"))


class ResolveTest(unittest.TestCase):
    """Each kind of link, and what the site needs in its place."""

    def test_source_file_goes_to_the_forge(self):
        """A source file is linked on the forge, with its line anchor."""
        self.assertEqual(link("../internal/config/config.go#L10"), f"{FORGE}/blob/main/internal/config/config.go#L10")

    def test_source_directory_goes_to_the_forge_tree(self):
        """A source directory is linked as a forge tree."""
        self.assertEqual(link("../../internal/", "adr/0001-first.md"), f"{FORGE}/tree/main/internal")

    def test_unpublished_page_goes_to_the_forge(self):
        """A page the site leaves out is linked on the forge."""
        self.assertEqual(link("compliance/draft.md"), f"{FORGE}/blob/main/docs/compliance/draft.md")

    def test_directory_with_a_page_goes_to_that_page(self):
        """A directory link opens the page of that directory."""
        self.assertEqual(link("adr/"), "adr/README.md")
        self.assertEqual(link("./", "adr/0001-first.md"), "README.md")

    def test_published_page_is_unchanged(self):
        """A link to a page of the site stays relative."""
        self.assertEqual(link("adr/0001-first.md#context"), "adr/0001-first.md#context")

    def test_missing_target_is_unchanged_so_strict_refuses_it(self):
        """A broken link stays, so the strict build reports it."""
        self.assertEqual(link("../internal/gone.go"), "../internal/gone.go")

    def test_path_out_of_the_repository_is_unchanged(self):
        """A path above the repository is not rewritten."""
        self.assertEqual(link("../../other/file.md"), "../../other/file.md")

    def test_absolute_links_and_anchors_are_unchanged(self):
        """Absolute addresses and anchors are not rewritten."""
        for value in ("https://example.org/a", "#part", "/root", "mailto:a@example.org", "//example.org/x"):
            self.assertEqual(link(value), value)


if __name__ == "__main__":
    unittest.main()
