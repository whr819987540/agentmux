#!/usr/bin/env python3
"""SemVer release tag guard and Latest-release resolver for AgentMux.

Ensures:
1. Only the highest SemVer tag triggers release builds (older tags skip build & release).
2. GitHub's `Latest` release always points to the highest SemVer stable tag, never by publish timestamp.
"""

from __future__ import annotations

import argparse
import functools
import json
import re
import sys
from dataclasses import dataclass
from typing import Iterable, Optional

SEMVER_TAG_RE = re.compile(
    r"^[vV](?P<major>0|[1-9][0-9]*)\.(?P<minor>0|[1-9][0-9]*)"
    r"(?:\.(?P<patch>0|[1-9][0-9]*))?"
    r"(?:-(?P<prerelease>[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?"
    r"(?:\+(?P<build>[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$"
)


@functools.total_ordering
@dataclass(frozen=True)
class SemVer:
    major: int
    minor: int
    patch: int
    prerelease: str = ""
    raw: str = ""

    @property
    def is_prerelease(self) -> bool:
        return bool(self.prerelease)

    @property
    def tauri_version(self) -> str:
        base = f"{self.major}.{self.minor}.{self.patch}"
        if self.prerelease:
            return f"{base}-{self.prerelease}"
        return base

    @property
    def msi_version(self) -> str:
        return f"{self.major}.{self.minor}.{self.patch}"

    @property
    def version_no_v(self) -> str:
        if self.raw.startswith(("v", "V")):
            return self.raw[1:]
        return self.tauri_version

    def _cmp_key(self, other: "SemVer") -> int:
        for a, b in (
            (self.major, other.major),
            (self.minor, other.minor),
            (self.patch, other.patch),
        ):
            if a != b:
                return -1 if a < b else 1

        if self.prerelease == other.prerelease:
            return 0
        # Stable release has higher precedence than any prerelease
        if not self.prerelease:
            return 1
        if not other.prerelease:
            return -1

        a_parts = self.prerelease.split(".")
        b_parts = other.prerelease.split(".")
        for ap, bp in zip(a_parts, b_parts):
            if ap == bp:
                continue
            a_is_num = ap.isdigit()
            b_is_num = bp.isdigit()
            if a_is_num and b_is_num:
                an, bn = int(ap), int(bp)
                if an != bn:
                    return -1 if an < bn else 1
            elif a_is_num and not b_is_num:
                return -1
            elif not a_is_num and b_is_num:
                return 1
            else:
                return -1 if ap < bp else 1

        if len(a_parts) != len(b_parts):
            return -1 if len(a_parts) < len(b_parts) else 1
        return 0

    def __eq__(self, other: object) -> bool:
        if not isinstance(other, SemVer):
            return NotImplemented
        return self._cmp_key(other) == 0

    def __lt__(self, other: "SemVer") -> bool:
        if not isinstance(other, SemVer):
            return NotImplemented
        return self._cmp_key(other) < 0


def parse_semver_tag(tag: str) -> Optional[SemVer]:
    """Parse a Git tag like 'v0.1.3', 'v0.1.3-rc.1', or 'v0.2' into SemVer."""
    s = tag.strip()
    m = SEMVER_TAG_RE.match(s)
    if not m:
        return None
    major = int(m.group("major"))
    minor = int(m.group("minor"))
    patch_str = m.group("patch")
    patch = int(patch_str) if patch_str is not None else 0
    prerelease = m.group("prerelease") or ""
    return SemVer(major=major, minor=minor, patch=patch, prerelease=prerelease, raw=s)


def extract_tags_from_lines(lines: Iterable[str]) -> list[str]:
    """Extract tag names from plain tag lines or `git ls-remote --tags --refs` output."""
    tags: list[str] = []
    for raw_line in lines:
        line = raw_line.strip()
        if not line:
            continue
        # Ignore peeled tag lines if caller forgot `--refs`
        if line.endswith("^{}"):
            continue
        if "\t" in line:
            ref = line.split("\t", 1)[1].strip()
        else:
            ref = line
        if ref.startswith("refs/tags/"):
            ref = ref[len("refs/tags/") :]
        if ref:
            tags.append(ref)
    return tags


def flatten_releases(payload: object) -> list[dict]:
    """Accept either a JSON list of releases or a slurped list-of-lists from `gh api --paginate --slurp`."""
    if not isinstance(payload, list):
        return []
    out: list[dict] = []
    for item in payload:
        if isinstance(item, dict):
            out.append(item)
        elif isinstance(item, list):
            for sub in item:
                if isinstance(sub, dict):
                    out.append(sub)
    return out


def evaluate_tag(
    target_tag: str,
    existing_tags: Iterable[str],
    published_releases: Iterable[dict] = (),
) -> dict[str, object]:
    """Evaluate whether target_tag is the highest SemVer tag and should become Latest."""
    target = parse_semver_tag(target_tag)
    if target is None:
        raise ValueError(
            f"Tag '{target_tag}' is not a valid SemVer tag (expected e.g. v0.1.3 or v0.1.3-rc.1)."
        )

    parsed_tags: list[SemVer] = [target]
    for raw in existing_tags:
        sv = parse_semver_tag(raw)
        if sv is not None:
            parsed_tags.append(sv)

    highest = max(parsed_tags)
    # Build only when target_tag has the highest SemVer across all existing v* tags.
    should_build = target >= highest

    stable_candidates: list[SemVer] = [sv for sv in parsed_tags if not sv.is_prerelease]
    for rel in published_releases:
        if rel.get("draft") or rel.get("prerelease"):
            continue
        rel_tag = str(rel.get("tag_name") or "").strip()
        sv = parse_semver_tag(rel_tag)
        if sv is not None and not sv.is_prerelease:
            stable_candidates.append(sv)

    highest_stable = max(stable_candidates) if stable_candidates else None
    make_latest = (
        should_build
        and not target.is_prerelease
        and highest_stable is not None
        and target >= highest_stable
    )

    reason = ""
    if not should_build:
        reason = (
            f"Tag {target.raw} is older than highest existing tag {highest.raw}; "
            "skipping build and release."
        )
    elif target.is_prerelease:
        reason = f"Tag {target.raw} is the newest tag (prerelease); publishing without Latest."
    elif make_latest:
        reason = f"Tag {target.raw} is the highest SemVer stable tag; publishing as Latest."
    else:
        highest_stable_raw = highest_stable.raw if highest_stable else "unknown"
        reason = (
            f"Tag {target.raw} is not newer than highest stable release {highest_stable_raw}; "
            "publishing without Latest."
        )

    return {
        "tag": target.raw,
        "version": target.version_no_v,
        "tauri_version": target.tauri_version,
        "msi_version": target.msi_version,
        "is_prerelease": target.is_prerelease,
        "highest_tag": highest.raw,
        "highest_stable_tag": highest_stable.raw if highest_stable else "",
        "should_build": should_build,
        "make_latest": make_latest,
        "reason": reason,
    }


def resolve_highest_stable_release(releases: Iterable[dict]) -> Optional[dict[str, object]]:
    """Return the non-draft, non-prerelease GitHub release with the highest SemVer tag."""
    best_sv: Optional[SemVer] = None
    best_rel: Optional[dict] = None
    for rel in releases:
        if rel.get("draft") or rel.get("prerelease"):
            continue
        tag_name = str(rel.get("tag_name") or "").strip()
        sv = parse_semver_tag(tag_name)
        if sv is None or sv.is_prerelease:
            continue
        rel_id = int(rel.get("id") or 0)
        if best_sv is None or sv > best_sv or (
            sv == best_sv and rel_id > int((best_rel or {}).get("id") or 0)
        ):
            best_sv = sv
            best_rel = rel

    if best_rel is None or best_sv is None:
        return None
    return {
        "id": int(best_rel.get("id") or 0),
        "tag_name": str(best_rel.get("tag_name") or ""),
        "semver": best_sv.raw,
    }


def write_github_outputs(path: str, data: dict[str, object]) -> None:
    def fmt(v: object) -> str:
        if isinstance(v, bool):
            return "true" if v else "false"
        return str(v)

    with open(path, "a", encoding="utf-8") as fh:
        for key in (
            "tag",
            "version",
            "tauri_version",
            "msi_version",
            "is_prerelease",
            "highest_tag",
            "highest_stable_tag",
            "should_build",
            "make_latest",
            "reason",
        ):
            val = fmt(data.get(key, "")).replace("\n", " ")
            fh.write(f"{key}={val}\n")


def cmd_check_tag(args: argparse.Namespace) -> int:
    existing_tags: list[str] = []
    if args.tags_stdin:
        existing_tags.extend(extract_tags_from_lines(sys.stdin))
    if args.tags_file:
        with open(args.tags_file, "r", encoding="utf-8") as fh:
            existing_tags.extend(extract_tags_from_lines(fh))

    published_releases: list[dict] = []
    if args.releases_json:
        with open(args.releases_json, "r", encoding="utf-8") as fh:
            raw_text = fh.read().strip()
            if raw_text:
                published_releases = flatten_releases(json.loads(raw_text))

    try:
        result = evaluate_tag(args.tag, existing_tags, published_releases)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.github_output:
        write_github_outputs(args.github_output, result)

    if args.json:
        print(json.dumps(result, ensure_ascii=False))
    else:
        for key, val in result.items():
            if isinstance(val, bool):
                val = "true" if val else "false"
            print(f"{key}={val}")

    if args.fail_if_older and not result["should_build"]:
        return 1
    return 0


def cmd_resolve_latest_release(args: argparse.Namespace) -> int:
    if args.releases_json:
        with open(args.releases_json, "r", encoding="utf-8") as fh:
            raw_text = fh.read().strip()
    else:
        raw_text = sys.stdin.read().strip()

    releases = flatten_releases(json.loads(raw_text)) if raw_text else []
    best = resolve_highest_stable_release(releases)
    if args.github_output:
        with open(args.github_output, "a", encoding="utf-8") as fh:
            fh.write(f"highest_release_id={best['id'] if best else ''}\n")
            fh.write(f"highest_release_tag={best['tag_name'] if best else ''}\n")

    print(json.dumps(best, ensure_ascii=False))
    return 0


def main(argv: Optional[list[str]] = None) -> int:
    parser = argparse.ArgumentParser(description="AgentMux SemVer release guard")
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_check = sub.add_parser("check-tag", help="Validate tag and check if it is the highest SemVer tag")
    p_check.add_argument("--tag", required=True, help="Target Git tag (e.g. v0.1.3)")
    p_check.add_argument("--tags-stdin", action="store_true", help="Read existing tags / ls-remote lines from stdin")
    p_check.add_argument("--tags-file", help="Path to file containing existing tags / ls-remote lines")
    p_check.add_argument("--releases-json", help="Optional path to GitHub releases JSON")
    p_check.add_argument("--github-output", help="Optional path to $GITHUB_OUTPUT")
    p_check.add_argument("--json", action="store_true", help="Output result as JSON")
    p_check.add_argument("--fail-if-older", action="store_true", help="Exit 1 if tag is not the highest SemVer tag")
    p_check.set_defaults(func=cmd_check_tag)

    p_latest = sub.add_parser("resolve-latest-release", help="Find highest SemVer stable GitHub Release")
    p_latest.add_argument("--releases-json", help="Path to GitHub releases JSON (defaults to stdin)")
    p_latest.add_argument("--github-output", help="Optional path to $GITHUB_OUTPUT")
    p_latest.set_defaults(func=cmd_resolve_latest_release)

    args = parser.parse_args(argv)
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
