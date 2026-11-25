# SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Check pip's dependency report against the semgrep override pins."""

import re
import sys
from pathlib import Path

NAME = r"[a-zA-Z0-9](?:[a-zA-Z0-9._-]*[a-zA-Z0-9])?"
RELEASE = r"(?:[0-9]+!)?[0-9]+(?:\.[0-9]+)*"
VERSION = (
    rf"{RELEASE}(?:(?:a|b|rc)[0-9]+)?(?:\.post[0-9]+)?(?:\.dev[0-9]+)?"
    r"(?:\+[a-zA-Z0-9]+(?:\.[a-zA-Z0-9]+)*)?"
)
SPECIFIER = rf"(?:[!=]={RELEASE}\.\*|(?:~=|==|!=|<=|>=|<|>){VERSION})"
PIN = re.compile(rf"({NAME})==({VERSION})")
CONFLICT = re.compile(
    rf"{NAME} {VERSION} has requirement (?P<dependency>{NAME})"
    rf"{SPECIFIER}(?:,{SPECIFIER})*, but you have "
    rf"(?P<installed_name>{NAME}) (?P<installed_version>{VERSION})\."
)
CLEAN = "No broken requirements found."


def normalize(name: str) -> str:
    """Return the PEP 503 normalized form of a package name."""
    return re.sub(r"[-_.]+", "-", name).lower()


def read_pins(path: Path) -> tuple[dict[str, str], list[list[str]]]:
    """Read the override pins and their blank-line or comment separated groups."""
    pins = {}
    groups = []
    group = []
    for number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        line = line.strip()
        if not line or line.startswith("#"):
            group = []
            continue
        match = PIN.fullmatch(line)
        if match is None:
            raise ValueError(f"{path}:{number}: invalid override pin {line!r}")
        name = normalize(match[1])
        if name in pins:
            raise ValueError(f"{path}:{number}: duplicate override {name}")
        pins[name] = match[2]
        if not group:
            groups.append(group)
        group.append(name)
    return pins, groups


def matching_pin(line: str, pins: dict[str, str]) -> str | None:
    """Return the override a pip check conflict line names at its pinned version."""
    match = CONFLICT.fullmatch(line)
    if match is None:
        return None
    name = normalize(match["dependency"])
    if name != normalize(match["installed_name"]):
        return None
    return name if pins.get(name) == match["installed_version"] else None


def check_output(
    lines: list[str], status: int, pins: dict[str, str], groups: list[list[str]]
) -> int:
    """Fail on any undeclared break and on any override group no break needs."""
    if status not in (0, 1):
        print(f"unexpected pip check exit code {status}", file=sys.stderr)
        return 1

    failed = not lines
    if failed:
        print(f"pip check produced no output (exit {status})", file=sys.stderr)
    elif status == 0 and lines == [CLEAN]:
        lines = []

    reported = set()
    for line in lines:
        name = matching_pin(line, pins) if status == 1 else None
        if name is None:
            print(f"unexpected pip check output: {line!r}", file=sys.stderr)
            failed = True
        else:
            reported.add(name)

    for group in groups:
        if reported.isdisjoint(group):
            print(
                f"override group {group[0]} ({len(group)} pins) no longer needed; drop it",
                file=sys.stderr,
            )
            failed = True
    return int(failed)


def main(args: list[str]) -> int:
    """Check a pip check output file and exit code against the override file."""
    try:
        overrides, output, status = args
        exit_code = int(status)
    except ValueError:
        print(
            "usage: pip_check.py <overrides.txt> <pip-check-output-file> <pip-check-exit-code>",
            file=sys.stderr,
        )
        return 2

    try:
        pins, groups = read_pins(Path(overrides))
        lines = Path(output).read_text(encoding="utf-8").splitlines()
    except (OSError, ValueError) as error:
        print(str(error), file=sys.stderr)
        return 2
    return check_output(lines, exit_code, pins, groups)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
