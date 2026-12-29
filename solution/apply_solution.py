#!/usr/bin/env python3
"""Apply a bundled unified diff with only the Python standard library.

The task container does not need a version-control client or a separate
diff utility. This small parser validates every context and removed line
before writing anything, supports new files and renames, and rejects paths
that would escape the repository root.
"""

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
HUNK_RE = re.compile(r"^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@")


class DiffError(RuntimeError):
    pass


def clean_path(raw):
    raw = raw.strip().split("\t", 1)[0]
    if raw == "/dev/null":
        return None
    if raw.startswith(("a/", "b/")):
        raw = raw[2:]
    path = Path(raw)
    if path.is_absolute() or ".." in path.parts or not raw:
        raise DiffError(f"unsafe diff path: {raw!r}")
    return path


def parse_sections(text):
    sections = []
    current = None
    for line in text.splitlines():
        if line.startswith("diff --git "):
            current = {"hunks": [], "old": None, "new": None}
            sections.append(current)
            continue
        if current is None:
            if line.strip():
                raise DiffError("diff content appears before the first file header")
            continue
        if line.startswith("rename from "):
            current["old"] = clean_path(line[len("rename from "):])
        elif line.startswith("rename to "):
            current["new"] = clean_path(line[len("rename to "):])
        elif line.startswith("--- "):
            current["old"] = clean_path(line[4:])
        elif line.startswith("+++ "):
            current["new"] = clean_path(line[4:])
        elif line.startswith("@@ "):
            match = HUNK_RE.match(line)
            if not match:
                raise DiffError(f"malformed hunk header: {line}")
            old_start = int(match.group(1))
            old_count = int(match.group(2) or "1")
            new_start = int(match.group(3))
            new_count = int(match.group(4) or "1")
            current["hunks"].append(
                {
                    "old_start": old_start,
                    "old_count": old_count,
                    "new_start": new_start,
                    "new_count": new_count,
                    "lines": [],
                }
            )
        elif current["hunks"] and line[:1] in {" ", "+", "-", "\\"}:
            current["hunks"][-1]["lines"].append(line)
        elif line.startswith(("index ", "new file mode ", "deleted file mode ", "similarity index ")):
            continue
        elif line.strip():
            raise DiffError(f"unsupported diff line: {line}")
    if not sections:
        raise DiffError("no file sections found")
    return sections


def apply_hunks(source_lines, hunks, label):
    result = []
    cursor = 0
    for hunk in hunks:
        start = hunk["old_start"] - 1 if hunk["old_count"] else hunk["old_start"]
        if start < cursor or start > len(source_lines):
            raise DiffError(f"{label}: hunk starts outside the source file")
        result.extend(source_lines[cursor:start])
        cursor = start
        old_seen = 0
        new_seen = 0
        no_newline = False
        for line in hunk["lines"]:
            marker, content = line[:1], line[1:]
            if marker == "\\":
                no_newline = True
                continue
            if marker in {" ", "-"}:
                if cursor >= len(source_lines) or source_lines[cursor] != content:
                    expected = source_lines[cursor] if cursor < len(source_lines) else "<end of file>"
                    raise DiffError(
                        f"{label}: context mismatch, expected {content!r}, found {expected!r}"
                    )
                cursor += 1
                old_seen += 1
            if marker in {" ", "+"}:
                result.append(content)
                new_seen += 1
            elif marker != "-":
                raise DiffError(f"{label}: unsupported hunk marker {marker!r}")
        if old_seen != hunk["old_count"] or new_seen != hunk["new_count"]:
            raise DiffError(
                f"{label}: hunk line counts differ from its header "
                f"({old_seen}/{hunk['old_count']} old, {new_seen}/{hunk['new_count']} new)"
            )
        expected_new_start = len(result) - new_seen + (1 if new_seen else 0)
        if hunk["new_count"] and expected_new_start != hunk["new_start"]:
            raise DiffError(f"{label}: hunk destination offset differs from its header")
        if no_newline and cursor != len(source_lines):
            raise DiffError(f"{label}: no-newline marker appears before end of file")
    result.extend(source_lines[cursor:])
    return result


def plan_operations(sections):
    operations = []
    for section in sections:
        old, new = section["old"], section["new"]
        if old is None and new is None:
            raise DiffError("file section has no source or destination path")
        label = str(new or old)
        if old is None:
            source_lines = []
        else:
            source = ROOT / old
            if not source.is_file():
                if new is not None and (ROOT / new).is_file():
                    operations.append(("already", old, new, None))
                    continue
                raise DiffError(f"{label}: source file is missing: {old}")
            source_lines = source.read_text(encoding="utf-8").splitlines()
        result_lines = apply_hunks(source_lines, section["hunks"], label)
        content = "\n".join(result_lines)
        if result_lines:
            content += "\n"
        if new is None:
            operations.append(("delete", old, None, None))
        else:
            destination = ROOT / new
            if destination.is_file() and destination.read_text(encoding="utf-8") == content:
                operations.append(("already", old, new, None))
            elif destination.exists() and old != new:
                raise DiffError(f"{label}: destination already exists with different content")
            else:
                operations.append(("write", old, new, content))
    return operations


def main(argv):
    if len(argv) != 2:
        print("usage: apply_solution.py <diff-file-relative-to-repository>", file=sys.stderr)
        return 2
    diff_path = ROOT / clean_path(argv[1])
    try:
        sections = parse_sections(diff_path.read_text(encoding="utf-8"))
        operations = plan_operations(sections)
        for action, old, new, content in operations:
            if action == "write":
                destination = ROOT / new
                destination.parent.mkdir(parents=True, exist_ok=True)
                destination.write_text(content, encoding="utf-8")
                if old is not None and old != new:
                    (ROOT / old).unlink()
                print(f"applied {new}")
            elif action == "delete":
                (ROOT / old).unlink()
                print(f"removed {old}")
            else:
                print(f"already applied {new}")
    except (DiffError, OSError, UnicodeDecodeError) as exc:
        print(f"apply_solution: {exc}", file=sys.stderr)
        return 1
    print(f"solution files processed: {len(operations)}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
