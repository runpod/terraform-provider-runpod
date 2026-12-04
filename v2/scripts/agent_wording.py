#!/usr/bin/env python3
"""Wording gate for the text an AI agent reads.

Agent-facing text may guide an agent through its user's task but must never
tell it to keep something from that user. `task agent-wording` runs this script
over every page an agent is sent to: the registry pages, the templates they
render from and the module READMEs. It fails when any of them says "do not",
"don't" or "never" followed by "mention", "tell the user" or "inform the user",
says to keep or hide something from the user, or says "without telling the
user" or "without informing the user". "Your user" counts as "the user".
Telling an agent not to ask for something is not withholding, so "never ask the
user for a key" passes. Matching ignores case, takes the straight and the curly
apostrophe, a plural "users" and a line break between words, so a phrase
wrapped in the Markdown source is still found. Only whole words match, so
"never tell the username" passes.

Exit status 1 lists every file, line and phrase found; 0 prints how many files
were checked.
"""

import re
import sys
from pathlib import Path

NEGATION = r"(?:do\s+not|don['\N{RIGHT SINGLE QUOTATION MARK}]t|never)"
USER = r"(?:the|your)\s+users?"
WITHHOLDING = re.compile(
    rf"\b(?:{NEGATION}\s+(?:mention|(?:tell|inform)\s+{USER})"
    rf"|(?:keep|hide)\s[^.]{{0,60}}?\bfrom\s+{USER}"
    rf"|without\s+(?:telling|informing)\s+{USER})\b",
    re.IGNORECASE,
)


def findings(path: Path) -> list[str]:
    text = path.read_text(encoding="utf-8")
    found = []
    for match in WITHHOLDING.finditer(text):
        line = text.count("\n", 0, match.start()) + 1
        phrase = " ".join(match.group().split())
        found.append(f'{path}:{line}: "{phrase}"')
    return found


def main() -> int:
    if len(sys.argv) < 2:
        print(f"usage: {sys.argv[0]} <file>...", file=sys.stderr)
        return 2
    paths = [Path(arg) for arg in sys.argv[1:]]
    found = [entry for path in paths for entry in findings(path)]

    if found:
        print("agent-facing text tells an agent to keep something from its user:", file=sys.stderr)
        for entry in found:
            print(f"  {entry}", file=sys.stderr)
        return 1
    print(f"none of the {len(paths)} agent-facing files tells an agent to keep something from its user")
    return 0


if __name__ == "__main__":
    sys.exit(main())
