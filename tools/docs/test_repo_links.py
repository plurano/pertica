# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Tests of the link hook: python3 -m unittest discover -s tools/docs."""

import unittest
from types import SimpleNamespace
from xml.etree import ElementTree

from repo_links import _Links, on_post_page, on_post_template, resolve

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


class LinksTest(unittest.TestCase):
    """The hook changes the links of a page and leaves its pictures alone."""

    def test_link_is_rewritten_and_picture_is_not(self):
        """Only the address of the link goes through the rewrite."""
        root = ElementTree.fromstring('<p><a href="../internal/x.go">x</a><img src="../internal/x.svg" /></p>')
        _Links(None, SimpleNamespace(rewrite=lambda value: f"{FORGE}/{value}")).run(root)
        self.assertEqual(root.find("a").get("href"), f"{FORGE}/../internal/x.go")
        self.assertEqual(root.find("img").get("src"), "../internal/x.svg")


class RepositoryFactsTest(unittest.TestCase):
    """The page keeps the repository link and loses the request for its facts."""

    def test_marker_goes_and_link_stays(self):
        """The marker that starts the request goes; the link stays."""
        html = '<a href="https://forge.example/o/n" class="md-source" data-md-component="source">o/n</a>'
        wanted = '<a href="https://forge.example/o/n" class="md-source">o/n</a>'
        self.assertEqual(on_post_page(html, page=None, config=None), wanted)
        self.assertEqual(on_post_template(html, template_name="404.html", config=None), wanted)

    def test_other_components_are_unchanged(self):
        """Markers of other components are not touched."""
        html = '<div data-md-component="search"></div>'
        self.assertEqual(on_post_page(html, page=None, config=None), html)

    def test_empty_page_is_unchanged(self):
        """An empty page is returned as it is."""
        self.assertEqual(on_post_page("", page=None, config=None), "")


if __name__ == "__main__":
    unittest.main()
