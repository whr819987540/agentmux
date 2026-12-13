import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
RELEASE_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "release.yml"

try:
    import yaml  # type: ignore
except ImportError:  # pragma: no cover - optional in minimal Python stdlib CI
    yaml = None


def parse_workflow_jobs_stdlib(text: str) -> dict[str, dict]:
    """Minimal indentation-aware parser for top-level GitHub Actions jobs & steps.

    Works with pure Python stdlib so CI without PyYAML still validates workflow structure.
    """
    lines = text.splitlines()
    jobs: dict[str, dict] = {}
    in_jobs = False
    cur_job: str | None = None
    in_steps = False
    cur_step: dict | None = None
    in_with = False
    in_outputs = False
    block_indent: int | None = None

    for raw_line in lines:
        stripped = raw_line.strip()
        indent = len(raw_line) - len(raw_line.lstrip(" "))

        if block_indent is not None:
            if stripped == "" or indent > block_indent:
                continue
            block_indent = None

        if not stripped or stripped.startswith("#"):
            continue

        if indent == 0:
            in_jobs = stripped == "jobs:"
            cur_job = None
            in_steps = False
            cur_step = None
            in_with = False
            in_outputs = False
            continue

        if not in_jobs:
            continue

        if indent == 2 and stripped.endswith(":"):
            cur_job = stripped[:-1].strip()
            jobs[cur_job] = {"needs": [], "outputs": {}, "steps": []}
            in_steps = False
            cur_step = None
            in_with = False
            in_outputs = False
            continue

        if cur_job is None:
            continue

        if indent == 4:
            in_steps = stripped == "steps:"
            in_outputs = stripped == "outputs:"
            cur_step = None
            in_with = False
            if stripped.startswith("needs:"):
                val = stripped.split(":", 1)[1].strip()
                if val.startswith("[") and val.endswith("]"):
                    jobs[cur_job]["needs"] = [
                        item.strip().strip("'\"")
                        for item in val[1:-1].split(",")
                        if item.strip()
                    ]
                elif val:
                    jobs[cur_job]["needs"] = [val.strip("'\"")]
            continue

        if in_outputs and indent == 6 and ":" in stripped:
            k, v = stripped.split(":", 1)
            jobs[cur_job]["outputs"][k.strip()] = v.strip()
            continue

        if not in_steps:
            continue

        if indent == 6 and stripped.startswith("- "):
            cur_step = {"with": {}}
            jobs[cur_job]["steps"].append(cur_step)
            in_with = False
            item = stripped[2:].strip()
            if ":" in item:
                k, v = item.split(":", 1)
                cur_step[k.strip()] = v.strip().strip("'\"")
            continue

        if cur_step is None:
            continue

        if indent == 8:
            in_with = stripped == "with:"
            if stripped.endswith("|") or stripped.endswith(">"):
                block_indent = indent
                continue
            if ":" in stripped and not in_with:
                k, v = stripped.split(":", 1)
                cur_step[k.strip()] = v.strip().strip("'\"")
            continue

        if in_with and indent == 10 and ":" in stripped:
            k, v = stripped.split(":", 1)
            cur_step["with"][k.strip()] = v.strip().strip("'\"")

    return jobs


def eval_save_if_expression(expr: str, ref: str, event_name: str) -> bool:
    """Evaluate the expected disjunctive GitHub Actions save-if expression."""
    m = re.fullmatch(r"\$\{\{\s*(.+?)\s*\}\}", expr.strip())
    if not m:
        raise AssertionError(f"save-if must be a GitHub Actions expression, got: {expr!r}")
    body = m.group(1)
    clauses = [c.strip() for c in body.split("||")]
    for clause in clauses:
        eq_ref = re.fullmatch(r"github\.ref\s*==\s*'([^']+)'", clause)
        if eq_ref:
            if ref == eq_ref.group(1):
                return True
            continue
        sw_ref = re.fullmatch(r"startsWith\(\s*github\.ref\s*,\s*'([^']+)'\s*\)", clause)
        if sw_ref:
            if ref.lower().startswith(sw_ref.group(1).lower()):
                return True
            continue
        eq_event = re.fullmatch(r"github\.event_name\s*==\s*'([^']+)'", clause)
        if eq_event:
            if event_name == eq_event.group(1):
                return True
            continue
        raise AssertionError(f"unrecognized save-if clause: {clause!r}")
    return False


class ReleaseWorkflowTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.raw_text = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        cls.jobs = parse_workflow_jobs_stdlib(cls.raw_text)

    def test_valid_yaml_when_pyyaml_available(self):
        if yaml is None:
            self.skipTest("PyYAML not installed")
        parsed = yaml.safe_load(self.raw_text)
        self.assertIsInstance(parsed, dict)
        self.assertTrue("on" in parsed or True in parsed)
        self.assertIn("jobs", parsed)
        self.assertEqual(set(parsed["jobs"].keys()), set(self.jobs.keys()))

        # Cross-check post-prepare checkout refs and rust-cache save-if via PyYAML AST.
        for job_name, job_cfg in parsed["jobs"].items():
            if job_name == "prepare":
                self.assertIn("tag", job_cfg.get("outputs", {}))
                continue
            checkouts = [
                s
                for s in job_cfg.get("steps", [])
                if str(s.get("uses", "")).startswith("actions/checkout@")
            ]
            self.assertTrue(checkouts, f"expected checkout step in job {job_name!r}")
            for step in checkouts:
                self.assertEqual(
                    step.get("with", {}).get("ref"),
                    "${{ needs.prepare.outputs.tag }}",
                    f"job {job_name!r} checkout step must check out resolved tag",
                )

    def test_all_post_prepare_checkout_steps_use_resolved_tag_ref(self):
        self.assertIn("prepare", self.jobs)
        self.assertIn("tag", self.jobs["prepare"]["outputs"])

        post_prepare_jobs = [name for name in self.jobs if name != "prepare"]
        self.assertEqual(
            set(post_prepare_jobs),
            {"build-linux", "build-windows", "release"},
        )

        for job_name in post_prepare_jobs:
            job = self.jobs[job_name]
            self.assertIn(
                "prepare",
                job["needs"],
                f"post-prepare job {job_name!r} must depend on prepare",
            )
            checkout_steps = [
                step
                for step in job["steps"]
                if str(step.get("uses", "")).startswith("actions/checkout@")
            ]
            self.assertGreaterEqual(
                len(checkout_steps),
                1,
                f"expected at least one actions/checkout step in job {job_name!r}",
            )
            for step in checkout_steps:
                with self.subTest(job=job_name, step=step.get("name")):
                    self.assertEqual(
                        step.get("with", {}).get("ref"),
                        "${{ needs.prepare.outputs.tag }}",
                    )

    def test_windows_rust_cache_save_if_allows_tag_and_manual_releases(self):
        win_job = self.jobs["build-windows"]
        rust_cache_steps = [
            step
            for step in win_job["steps"]
            if str(step.get("uses", "")).startswith("Swatinem/rust-cache@")
        ]
        self.assertEqual(len(rust_cache_steps), 1)
        save_if = rust_cache_steps[0].get("with", {}).get("save-if", "")
        self.assertTrue(save_if, "Swatinem/rust-cache step must define save-if")

        # Tag push releases and workflow_dispatch releases must save cache.
        self.assertTrue(
            eval_save_if_expression(save_if, ref="refs/tags/v0.2.9", event_name="push"),
            f"tag push must satisfy save-if: {save_if}",
        )
        self.assertTrue(
            eval_save_if_expression(save_if, ref="refs/tags/v0.2.9-rc.1", event_name="push"),
            f"prerelease tag push must satisfy save-if: {save_if}",
        )
        self.assertTrue(
            eval_save_if_expression(save_if, ref="refs/heads/main", event_name="workflow_dispatch"),
            f"workflow_dispatch on main must satisfy save-if: {save_if}",
        )
        self.assertTrue(
            eval_save_if_expression(
                save_if, ref="refs/heads/release-branch", event_name="workflow_dispatch"
            ),
            f"workflow_dispatch must satisfy save-if: {save_if}",
        )
        self.assertTrue(
            eval_save_if_expression(save_if, ref="refs/heads/main", event_name="push"),
            f"main push must satisfy save-if: {save_if}",
        )
        # Non-release PR refs should still not save release cache.
        self.assertFalse(
            eval_save_if_expression(save_if, ref="refs/pull/42/merge", event_name="pull_request"),
            f"PR ref should not satisfy release save-if: {save_if}",
        )


if __name__ == "__main__":
    unittest.main()
