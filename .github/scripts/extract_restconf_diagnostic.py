#!/usr/bin/env python3
"""Extract only allowlisted RESTCONF tags and sanitized schema paths from logs."""

from __future__ import annotations

import json
import re
import sys


ALLOWED_TAGS = {
    "access-denied",
    "bad-attribute",
    "bad-element",
    "data-exists",
    "data-missing",
    "in-use",
    "invalid-value",
    "lock-denied",
    "malformed-message",
    "missing-attribute",
    "missing-element",
    "operation-failed",
    "operation-not-supported",
    "partial-operation",
    "resource-denied",
    "rollback-failed",
    "too-big",
    "unknown-attribute",
    "unknown-element",
    "unknown-namespace",
}
DETAIL_RE = re.compile(r"::cvk-restconf-detail:: tag=([a-z-]+) path=(\S+)")
PATH_RE = re.compile(
    r"/[A-Za-z_][A-Za-z0-9_.:-]*(?:/[A-Za-z_][A-Za-z0-9_.:-]*(?:\[\*\])*)+"
)


def extract_details(lines: list[str]) -> list[dict[str, str]]:
    details: set[tuple[str, str]] = set()
    for line in lines:
        match = DETAIL_RE.search(line)
        if match is None:
            continue
        tag, path = match.groups()
        if tag in ALLOWED_TAGS and PATH_RE.fullmatch(path):
            details.add((tag, path))
    return [
        {"tag": tag, "path": path}
        for tag, path in sorted(details)
    ]


def main() -> None:
    result = {"details": extract_details(sys.stdin)}
    json.dump(result, sys.stdout, sort_keys=True)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
