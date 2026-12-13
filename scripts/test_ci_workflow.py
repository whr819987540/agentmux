"""Behavioural tests for the docs-only classifier embedded in ci.yml.

The classifier runs as a Python heredoc inside the `Detect Changes` job. These
tests extract that exact script, run it against a fake `gh` that serves canned
GitHub API JSON, and check the emitted `docs_only=` value.
"""

import json
import os
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
CI_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "ci.yml"

FAKE_GH = """#!/usr/bin/env python3
import os
import sys

sys.stdout.write(open(os.environ["FAKE_GH_RESPONSE"], encoding="utf-8").read())
"""


def extract_docs_only_script() -> str:
    lines = CI_WORKFLOW.read_text(encoding="utf-8").splitlines()
    start = next(i for i, line in enumerate(lines) if "<<'PY'" in line and "docs_only" in line)
    end = next(i for i in range(start + 1, len(lines)) if lines[i].strip() == "PY")
    return textwrap.dedent("\n".join(lines[start + 1 : end])) + "\n"


class DocsOnlyClassifierTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_docs_only_script()

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name)
        gh = self.tmp / "gh"
        gh.write_text(FAKE_GH, encoding="utf-8")
        gh.chmod(gh.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
        self.response = self.tmp / "response.json"

    def tearDown(self):
        self._tmp.cleanup()

    def classify(self, event: str, payload) -> str:
        self.response.write_text(json.dumps(payload), encoding="utf-8")
        env = os.environ.copy()
        env.update(
            {
                "PATH": f"{self.tmp}{os.pathsep}{env.get('PATH', '')}",
                "FAKE_GH_RESPONSE": str(self.response),
                "EVENT_NAME": event,
                "GITHUB_REPOSITORY": "owner/repo",
                "PR_NUMBER": "7",
                "BEFORE_SHA": "1" * 40,
                "AFTER_SHA": "2" * 40,
            }
        )
        res = subprocess.run(
            [sys.executable, "-I", "-c", self.script],
            env=env,
            capture_output=True,
            text=True,
            check=True,
        )
        out = [line for line in res.stdout.splitlines() if line.startswith("docs_only=")]
        self.assertEqual(len(out), 1, f"unexpected classifier output: {res.stdout!r} / {res.stderr!r}")
        return out[0].split("=", 1)[1]

    # --- pull_request: `gh api --paginate --slurp .../pulls/N/files` (list of pages)
    def test_pr_docs_only_changes_skip_heavy_jobs(self):
        pages = [[{"filename": "README.md", "status": "modified"}, {"filename": "dev-docs/plan.txt", "status": "added"}]]
        self.assertEqual(self.classify("pull_request", pages), "true")

    def test_pr_code_change_runs_full_ci(self):
        pages = [[{"filename": "README.md"}], [{"filename": "internal/server/server.go"}]]
        self.assertEqual(self.classify("pull_request", pages), "false")

    def test_pr_rename_of_code_into_dev_docs_runs_full_ci(self):
        # R2-L-08: only the new path is docs; the old path is deleted code.
        pages = [[{"filename": "dev-docs/old_main.go", "previous_filename": "cmd/agentmux/main.go", "status": "renamed"}]]
        self.assertEqual(self.classify("pull_request", pages), "false")

    def test_pr_rename_of_code_to_markdown_runs_full_ci(self):
        pages = [[{"filename": "internal/tree/notes.md", "previous_filename": "internal/tree/projection.go", "status": "renamed"}]]
        self.assertEqual(self.classify("pull_request", pages), "false")

    def test_pr_rename_between_docs_stays_docs_only(self):
        pages = [[{"filename": "dev-docs/b.md", "previous_filename": "dev-docs/a.md", "status": "renamed"}]]
        self.assertEqual(self.classify("pull_request", pages), "true")

    # --- push: `gh api repos/.../compare/before...after`
    def test_push_rename_of_code_into_dev_docs_runs_full_ci(self):
        payload = {"files": [{"filename": "dev-docs/x.go", "previous_filename": "internal/pty/manager.go", "status": "renamed"}]}
        self.assertEqual(self.classify("push", payload), "false")

    def test_push_docs_only(self):
        payload = {"files": [{"filename": "AGENTS.md", "status": "modified"}]}
        self.assertEqual(self.classify("push", payload), "true")


if __name__ == "__main__":
    unittest.main()
