# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""MkDocs hook: point links that leave the site at the repository.

The Markdown pages under docs/ are read on the forge too, so they link source
files and unpublished pages with relative paths. The site does not hold those
files. This hook rewrites such a link to the file's address on the forge when
the file exists, and a link to a directory to that directory's page when it has
one. A link whose target does not exist stays as it is, so `mkdocs build
--strict` still refuses it, and so it does with a missing picture. A page that
loads a picture or a script from another host stops the build: every reader's
browser would call that host.
"""

import posixpath
import re
from pathlib import Path
from urllib.parse import unquote, urlsplit

from markdown.extensions import Extension
from markdown.treeprocessors import Treeprocessor

DIRECTORY_PAGES = ("index.md", "README.md")


def resolve(link, page, docs, published, exists, base):
    """Return the link the site needs; the same link when nothing changes.

    page and docs are slash-separated paths, page relative to docs and docs
    relative to the repository. published holds the site's own files relative to
    docs. exists maps a repository path to "file", "directory" or None. base is
    the forge address and branch, ("https://forge/owner/name", "main").
    """
    parts = urlsplit(link)
    if parts.scheme or parts.netloc or not parts.path or parts.path.startswith("/"):
        return link
    target = posixpath.normpath(posixpath.join(docs, posixpath.dirname(page), unquote(parts.path)))
    if target == ".." or target.startswith("../"):
        return link
    rest = f"?{parts.query}" if parts.query else ""
    rest += f"#{parts.fragment}" if parts.fragment else ""
    inside = posixpath.relpath(target, docs)
    if inside in published:
        return link
    kind = exists(target)
    if kind is None:
        return link
    if kind == "directory":
        for name in DIRECTORY_PAGES:
            candidate = posixpath.normpath(posixpath.join(inside, name))
            if candidate in published:
                return posixpath.relpath(candidate, posixpath.dirname(page) or ".") + rest
    view = "tree" if kind == "directory" else "blob"
    repository, branch = base
    suffix = "" if target == "." else f"/{target}"
    return f"{repository}/{view}/{branch}{suffix}{rest}"


class _Links(Treeprocessor):
    """Rewrites the links of one rendered page."""

    def __init__(self, md, state):
        """Keep the state that knows the page being rendered."""
        super().__init__(md)
        self.state = state

    def run(self, root):
        """Rewrite every link under root; a picture's address stays as it is."""
        for element in root.iter("a"):
            link = element.get("href")
            if link:
                element.set("href", self.state.rewrite(link))


class _State(Extension):
    """The page being rendered; MkDocs renders one page at a time."""

    def __init__(self, config):
        """Read the paths and the forge address from the site configuration."""
        super().__init__()
        self.root = Path(config["config_file_path"]).resolve().parent
        self.docs = Path(config["docs_dir"]).resolve().relative_to(self.root).as_posix()
        branch = (config["edit_uri"] or "").split("/")[1:2]
        if not config["repo_url"] or not branch:
            raise ValueError("repo_links.py needs repo_url and edit_uri (edit/<branch>/docs/) in mkdocs.yml")
        self.base = (config["repo_url"].rstrip("/"), branch[0])
        self.page = "index.md"
        self.published = frozenset()

    def extendMarkdown(self, md):
        """Register the processor to run before MkDocs checks the links."""
        # MkDocs resolves and checks links in its own processor at priority 0.
        md.treeprocessors.register(_Links(md, self), "repo_links", 1)

    def exists(self, path):
        """Return "directory", "file" or None for a repository path."""
        target = self.root / path
        if target.is_dir():
            return "directory"
        return "file" if target.is_file() else None

    def rewrite(self, link):
        """Return the link the site needs on the current page."""
        return resolve(link, self.page, self.docs, self.published, self.exists, self.base)


_STATE = {}


def on_config(config):
    """Add the link processor to the site's Markdown extensions."""
    state = _State(config)
    _STATE["current"] = state
    config["markdown_extensions"].append(state)
    return config


def on_page_markdown(markdown, page, config, files):  # pylint: disable=unused-argument
    """Record which page is rendered next and which files the site holds."""
    state = _STATE["current"]
    state.page = page.file.src_uri
    state.published = frozenset(f.src_uri for f in files if not f.inclusion.is_excluded())
    return markdown


# The theme's script asks api.github.com for stars and forks of the repository
# when it finds this marker, so every reader's browser would call another host.
_REPOSITORY_FACTS = ' data-md-component="source"'


def without_repository_facts(html):
    """Return the page without the marker; the repository link itself stays."""
    return html.replace(_REPOSITORY_FACTS, "")


# An element that loads its source as soon as the page opens. MkDocs checks
# relative addresses only, so it accepts one of these with another host.
_LOADS_FROM_HOST = re.compile(
    r"""<(?:audio|embed|iframe|img|script|source|track|video)\b[^>]*?"""
    r"""\s(?:src|srcset|poster)\s*=\s*["']?\s*((?:https?:)?//[^\s"'>]+)""",
    re.IGNORECASE,
)


def refuse_other_hosts(html, name):
    """Raise ValueError when the page called name loads a file from another host."""
    found = _LOADS_FROM_HOST.search(html)
    if found:
        raise ValueError(f"{name} loads {found.group(1)}; keep the file under docs/")


def on_post_page(output, page, config):  # pylint: disable=unused-argument
    """Keep every built page free of requests to another host."""
    refuse_other_hosts(output, page.file.src_uri)
    return without_repository_facts(output)


def on_post_template(output_content, template_name, config):  # pylint: disable=unused-argument
    """Do the same for pages without Markdown, such as the 404 page."""
    refuse_other_hosts(output_content, template_name)
    return without_repository_facts(output_content)
