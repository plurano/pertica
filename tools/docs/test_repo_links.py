# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Tests of the link hook: python3 -m unittest discover -s tools/docs."""

import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

from markdown import Markdown
from markdown.treeprocessors import Treeprocessor
from repo_links import (
    _Links,
    on_config,
    on_page_markdown,
    on_post_build,
    on_post_page,
    on_post_template,
    resolve,
)

FORGE = "https://forge.example/owner/name"
PAGE = SimpleNamespace(file=SimpleNamespace(src_uri="guide.md"))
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

    def test_query_stays_in_front_of_the_anchor(self):
        """The forge needs the query to show the source of a Markdown file."""
        self.assertEqual(
            link("compliance/draft.md?plain=1#L10"),
            f"{FORGE}/blob/main/docs/compliance/draft.md?plain=1#L10",
        )
        self.assertEqual(link("adr/?q=x#part"), "adr/README.md?q=x#part")

    def test_reserved_characters_stay_encoded(self):
        """A file name may hold the characters that end a path in an address."""
        for name, address in (
            ("a#1.md", "a%231.md"),
            ("a?.md", "a%3F.md"),
            ("a%20.md", "a%2520.md"),
            ("ä b", "%C3%A4%20b"),
        ):
            with self.subTest(name):
                rewritten = resolve(
                    address, "guide.md", "docs", PUBLISHED, {f"docs/{name}": "file"}.get, (FORGE, "main")
                )
                self.assertEqual(rewritten, f"{FORGE}/blob/main/docs/{address}")
        published = PUBLISHED | {"a#1/index.md"}
        rewritten = resolve("a%231/", "guide.md", "docs", published, {"docs/a#1": "directory"}.get, (FORGE, "main"))
        self.assertEqual(rewritten, "a%231/index.md")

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
        renderer = Markdown()
        links = _Links(renderer, SimpleNamespace(rewrite=lambda value: f"{FORGE}/{value}"))
        renderer.treeprocessors.register(links, "links", 0)
        html = renderer.convert("[x](../internal/x.go) ![x](../internal/x.svg)")
        self.assertIn(f'<a href="{FORGE}/../internal/x.go">x</a>', html)
        self.assertIn('src="../internal/x.svg"', html)


class StateTest(unittest.TestCase):
    """The hook reads the site configuration and the files the site holds."""

    def setUp(self):
        """Create a small repository with one source file and one draft page."""
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        for name in ("docs/guide.md", "docs/draft.md", "src/lib.rs"):
            (self.root / name).parent.mkdir(exist_ok=True)
            (self.root / name).write_text("", encoding="utf-8")

    def config(self, **changes):
        """Return a site configuration of that repository with changes."""
        return {
            "config_file_path": str(self.root / "mkdocs.yml"),
            "docs_dir": str(self.root / "docs"),
            "repo_url": f"{FORGE}/",
            "edit_uri": "edit/trunk/docs/",
            "markdown_extensions": [],
        } | changes

    def test_page_links_use_the_branch_and_the_published_files(self):
        """The branch comes from edit_uri, and an excluded page counts as unpublished."""
        config = on_config(self.config())
        (state,) = config["markdown_extensions"]
        files = [
            SimpleNamespace(src_uri=name, inclusion=SimpleNamespace(is_excluded=lambda out=out: out))
            for name, out in (("guide.md", False), ("draft.md", True))
        ]
        self.assertEqual(on_page_markdown("text", PAGE, config, files), "text")
        self.assertEqual(state.rewrite("guide.md"), "guide.md")
        self.assertEqual(state.rewrite("draft.md"), f"{FORGE}/blob/trunk/docs/draft.md")
        self.assertEqual(state.rewrite("../src/lib.rs"), f"{FORGE}/blob/trunk/src/lib.rs")
        self.assertEqual(state.rewrite("../src"), f"{FORGE}/tree/trunk/src")
        self.assertEqual(state.rewrite("../src/gone.rs"), "../src/gone.rs")

    def test_links_are_rewritten_before_mkdocs_checks_them(self):
        """A processor at the priority MkDocs uses sees the forge address."""
        config = on_config(self.config())
        on_page_markdown("text", PAGE, config, [])
        seen = []
        check = Treeprocessor()
        check.run = lambda root: seen.extend(a.get("href") for a in root.iter("a"))
        renderer = Markdown(extensions=config["markdown_extensions"])
        renderer.treeprocessors.register(check, "check", 0)
        renderer.convert("[x](../src/lib.rs)")
        self.assertEqual(seen, [f"{FORGE}/blob/trunk/src/lib.rs"])

    def test_configuration_without_address_or_branch_is_refused(self):
        """Without a forge address or a branch the build stops."""
        for changes in ({"repo_url": None}, {"edit_uri": None}, {"edit_uri": "edit"}, {"edit_uri": "edit//docs/"}):
            with self.subTest(changes), self.assertRaisesRegex(ValueError, "repo_url and edit_uri"):
                on_config(self.config(**changes))


class RepositoryFactsTest(unittest.TestCase):
    """The page keeps the repository link and loses the request for its facts."""

    def test_marker_goes_and_link_stays(self):
        """The marker that starts the request goes; the link stays."""
        html = '<a href="https://forge.example/o/n" class="md-source" data-md-component="source">o/n</a>'
        wanted = '<a href="https://forge.example/o/n" class="md-source">o/n</a>'
        self.assertEqual(on_post_page(html, page=PAGE, config=None), wanted)
        self.assertEqual(on_post_template(html, template_name="404.html", config=None), wanted)

    def test_other_components_are_unchanged(self):
        """Markers of other components are not touched."""
        html = '<div data-md-component="search"></div>'
        self.assertEqual(on_post_page(html, page=PAGE, config=None), html)

    def test_empty_page_is_unchanged(self):
        """An empty page is returned as it is."""
        self.assertEqual(on_post_page("", page=PAGE, config=None), "")


class OtherHostsTest(unittest.TestCase):
    """A page may link another host and may not load anything from it."""

    def test_file_from_another_host_is_refused(self):
        """A picture from Markdown, a raw element and a template stop the build."""
        picture = Markdown().convert("![x](https://example.org/x.svg)")
        for html in (
            picture,
            '<img alt="x" src="//example.org/x.svg">',
            "<script src=https://example.org/x.js></script>",
            '<source media="print" srcset="https://example.org/x.png 2x">',
            '<img alt="x" srcset="x.png 1x, https://example.org/x.png 2x">',
            '<link rel="stylesheet" href="https://example.org/x.css">',
            '<link rel="alternate stylesheet" href="https://example.org/x.css">',
            '<link rel="preconnect" href="https://example.org">',
            '<object data="x.svg"></object>',
            '<embed src="x.svg">',
            '<iframe src="x.html"></iframe>',
            '<iframe src="data:text/html,%3Cimg%20src%3Dhttps%3A%2F%2Fexample.org%2Fx.png%3E"></iframe>',
            '<meta http-equiv="Refresh" content="0; url=https://example.org/">',
            '<script src="data:text/javascript,import(1)"></script>',
            '<link rel="stylesheet" href="data:text/css,@import%20%22https://example.org/x.css%22">',
            '<svg><image href="https://example.org/x.svg"/></svg>',
            '<p style="background: url(https://example.org/x.png)">x</p>',
            '<style>@import "https://example.org/x.css";</style>',
            '<style>@import url("https://example.org/x.css");</style>',
            "<style>@import url(//example.org/x.css);</style>",
            '<style>@import/**/"https://example.org/x.css";</style>',
            """<p style="background: image-set('x.png' 1x, 'https://example.org/x.png' 2x)">x</p>""",
            """<p style="background: image-set('data:image/png;base64,eA' 1x, '//example.org/x' 2x)">x</p>""",
            """<style>p { background: image-set(url("x.png") type("image/png"), "//example.org/x" 2x) }</style>""",
            r"""<style>p { background: image-set("a\")" 1x, "//example.org/x" 2x) }</style>""",
            r"<style>p { background: url(\68ttps://example.org/x.png) }</style>",
            r"<style>p { background: u\72 l(https://example.org/x.png) }</style>",
            r"<style>p { background: url(\/\/example.org/x.png) }</style>",
            """<style>p { content: "/*"; background: url(//example.org/x); quotes: "*/" }</style>""",
            '<svg><script href="https://example.org/x.js"></script></svg>',
            '<svg><path fill="url(https://example.org/x.svg#a)"/></svg>',
            '<img alt="x" src="ht\ntps://example.org/x.svg">',
            '<img alt="x" src="ftp://example.org/x.svg">',
            '<base href="https://example.org/">',
            '<iframe srcdoc="&lt;img src=https://example.org/x.png&gt;"></iframe>',
            """<style>p { content: "url(https://example.org/x.png)" }</style>""",
        ):
            with self.subTest(html), self.assertRaisesRegex(ValueError, "guide.md loads"):
                on_post_page(html, page=PAGE, config=None)
        with self.assertRaisesRegex(ValueError, "404.html loads https://example.org/x.svg"):
            on_post_template(picture, template_name="404.html", config=None)

    def test_own_files_links_and_shown_code_are_unchanged(self):
        """Files of the site, links and code on the page are not refused."""
        for text in (
            "![x](assets/x.svg#only-dark)",
            "[x](https://example.org/x.svg)",
            '    <img src="https://example.org/x.svg">',
            '<link rel="canonical" href="https://example.org/guide/">',
            '<img alt="x" srcset="x.png 1x, y.png 2x">',
            '<!-- <img src="https://example.org/x.svg"> -->',
            '<img alt="x" src="data:image/png;base64,eA==">',
            """<style>p { background: image-set("x.png" 1x); content: "https://example.org" }</style>""",
            "<style>/* url(https://example.org/x.png) */ p { color: red }</style>",
            '<svg><path fill="url(#a)"/></svg>',
            "<style>p { background: url(x.png) }</style><p>url(https://example.org/x.png)</p>",
        ):
            with self.subTest(text):
                html = Markdown().convert(text)
                self.assertEqual(on_post_page(html, page=PAGE, config=None), html)

    def test_style_sheets_of_the_site_are_checked(self):
        """A style sheet may use its own files and none from another host."""
        with tempfile.TemporaryDirectory() as folder:
            sheet = Path(folder) / "assets" / "site.css"
            sheet.parent.mkdir()
            sheet.write_text("p { background: url('../x.png') }", encoding="utf-8")
            on_post_build({"site_dir": folder})
            for css in (
                "p { background: url('//example.org/x') }",
                "@import url('//example.org/x');",
                "@import url(//example.org/x);",
            ):
                sheet.write_text(css, encoding="utf-8")
                with self.subTest(css), self.assertRaisesRegex(ValueError, "assets/site.css loads //example.org/x;"):
                    on_post_build({"site_dir": folder})


if __name__ == "__main__":
    unittest.main()
