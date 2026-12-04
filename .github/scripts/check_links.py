#!/usr/bin/env python3
"""Check that every relative link in the repo's Markdown files points at a file that exists,
and that every #anchor matches a heading in the target file. Web links are not fetched, so the
check never fails because some other site is down."""
import os
import re
import subprocess
import sys
from urllib.parse import unquote

FENCE = re.compile(r"^\s*(```|~~~)")
INLINE_LINK = re.compile(r"!?\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+\"[^\"]*\")?\s*\)")
REF_LINK = re.compile(r"^\s*\[[^\]]+\]:\s*<?(\S+?)>?(?:\s+\"[^\"]*\")?\s*$")
HEADING = re.compile(r"^\s{0,3}#{1,6}\s+(.*?)\s*#*\s*$")
SKIP = ("http://", "https://", "mailto:", "tel:")


def lines_outside_code(path):
    in_fence = False
    with open(path, encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            if FENCE.match(line):
                in_fence = not in_fence
                continue
            if not in_fence:
                yield n, re.sub(r"`[^`]*`", "", line)


def slug(text):
    # GitHub's rule: lower case, drop punctuation except - and _, spaces become -.
    text = re.sub(r"[`*]", "", text.strip().lower())
    text = re.sub(r"[^\w\- ]", "", text)
    return text.replace(" ", "-")


def anchors(path, cache={}):
    if path not in cache:
        seen = {}
        with open(path, encoding="utf-8") as f:
            in_fence = False
            for line in f:
                if FENCE.match(line):
                    in_fence = not in_fence
                    continue
                m = None if in_fence else HEADING.match(line)
                if m:
                    s = slug(m.group(1))
                    seen[s] = seen.get(s, -1) + 1
            cache[path] = {s if i == 0 else f"{s}-{i}" for s, c in seen.items() for i in range(c + 1)}
    return cache[path]


def main():
    files = subprocess.run(["git", "ls-files", "*.md"], capture_output=True, text=True, check=True).stdout.split()
    broken = 0
    for md in files:
        for n, line in lines_outside_code(md):
            targets = INLINE_LINK.findall(line)
            ref = REF_LINK.match(line)
            if ref:
                targets.append(ref.group(1))
            for link in targets:
                if link.startswith(SKIP):
                    continue
                path, _, frag = unquote(link).partition("#")
                target = os.path.normpath(os.path.join(os.path.dirname(md), path)) if path else md
                if not os.path.exists(target):
                    print(f"{md}:{n}: {link}: no such file")
                    broken += 1
                elif frag and target.endswith(".md") and frag.lower() not in anchors(target):
                    print(f"{md}:{n}: {link}: no heading #{frag} in {target}")
                    broken += 1
    print(f"checked {len(files)} files, {broken} broken links")
    return 1 if broken else 0


if __name__ == "__main__":
    sys.exit(main())
