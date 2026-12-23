import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
RELEASE_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "release.yml"
CI_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "ci.yml"
LINUX_DESKTOP_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "linux-tauri.yml"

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
    # (dict, key) receiving the lines of a `with:` block scalar (e.g. `path: |`).
    block_target: tuple[dict, str] | None = None

    for raw_line in lines:
        stripped = raw_line.strip()
        indent = len(raw_line) - len(raw_line.lstrip(" "))

        if block_indent is not None:
            if stripped == "" or indent > block_indent:
                if block_target is not None and stripped:
                    target, key = block_target
                    prev = target[key]
                    target[key] = stripped if prev in ("|", ">") else prev + "\n" + stripped
                continue
            block_indent = None
            block_target = None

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
            jobs[cur_job] = {"needs": [], "if": "", "outputs": {}, "steps": []}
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
            if stripped.startswith("if:"):
                jobs[cur_job]["if"] = stripped.split(":", 1)[1].strip().strip("'\"")
            elif stripped.startswith("needs:"):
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
            val = v.strip().strip("'\"")
            cur_step["with"][k.strip()] = val
            if val in ("|", ">"):
                block_indent = indent
                block_target = (cur_step["with"], k.strip())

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
        cls.ci_raw_text = CI_WORKFLOW.read_text(encoding="utf-8")
        cls.ci_jobs = parse_workflow_jobs_stdlib(cls.ci_raw_text)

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
                self.assertIn("checkout_ref", job_cfg.get("outputs", {}))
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
                    "${{ needs.prepare.outputs.checkout_ref }}",
                    f"job {job_name!r} checkout step must check out the resolved ref (tag, or github.sha for a new dispatch tag)",
                )

    def test_all_post_prepare_checkout_steps_use_resolved_checkout_ref(self):
        self.assertIn("prepare", self.jobs)
        self.assertIn("tag", self.jobs["prepare"]["outputs"])
        self.assertIn("checkout_ref", self.jobs["prepare"]["outputs"])
        self.assertIn("tag_exists", self.jobs["prepare"]["outputs"])

        post_prepare_jobs = [name for name in self.jobs if name != "prepare"]
        self.assertEqual(
            set(post_prepare_jobs),
            {"build-linux", "build-windows", "build-linux-desktop", "release"},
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
                        "${{ needs.prepare.outputs.checkout_ref }}",
                    )

    def test_dispatch_with_new_tag_builds_and_tags_dispatched_commit(self):
        # R2-L-07: a workflow_dispatch tag that does not exist yet must not be
        # checked out by name; prepare falls back to github.sha and the publish
        # step creates the tag on that same commit.
        self.assertIn('CHECKOUT_REF="refs/tags/${RESOLVED_TAG}"', self.raw_text)
        self.assertIn('CHECKOUT_REF="${GITHUB_SHA}"', self.raw_text)
        publish = [
            step
            for step in self.jobs["release"]["steps"]
            if str(step.get("uses", "")).startswith("softprops/action-gh-release@")
        ]
        self.assertEqual(len(publish), 1)
        self.assertEqual(
            publish[0].get("with", {}).get("target_commitish"),
            "${{ needs.prepare.outputs.tag_exists != 'true' && github.sha || '' }}",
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

    def test_linux_desktop_packages_are_built_and_published(self):
        # The updater matches these names exactly (`select_release_assets` in agentmux-core)
        # and only installs files listed in SHA256SUMS.txt.
        self.assertIn("build-linux-desktop", self.jobs["release"]["needs"])
        for name in ("AgentMux_${TAURI_VERSION}_amd64.deb", "AgentMux_${TAURI_VERSION}_amd64.AppImage"):
            self.assertIn(name, self.raw_text)
        sums = self.raw_text.split("LC_ALL=C sha256sum", 1)[1].split("> SHA256SUMS.txt", 1)[0]
        for var in ("${DEB_FILE}", "${APPIMAGE_FILE}"):
            self.assertIn(var, sums)

        # Release builds restore the cache that main warms up.
        warm = parse_workflow_jobs_stdlib(LINUX_DESKTOP_WORKFLOW.read_text(encoding="utf-8"))
        keys = {
            step["with"].get("shared-key")
            for job in (self.jobs["build-linux-desktop"], warm["warm-release-cache"])
            for step in job["steps"]
            if str(step.get("uses", "")).startswith("Swatinem/rust-cache@")
        }
        self.assertEqual(keys, {"linux-desktop-release"})

    def test_linux_release_uses_shared_warmed_go_cache_and_skips_duplicate_ci_tests(self):
        linux_job = self.jobs["build-linux"]

        setup_go_steps = [
            step
            for step in linux_job["steps"]
            if str(step.get("uses", "")).startswith("actions/setup-go@")
        ]
        self.assertEqual(len(setup_go_steps), 1)
        self.assertEqual(
            setup_go_steps[0].get("with", {}).get("cache"),
            "false",
            "build-linux must disable setup-go built-in cache to avoid tag-scoped cache misses and dead uploads",
        )

        restore_steps = [
            step
            for step in linux_job["steps"]
            if str(step.get("uses", "")).startswith("actions/cache/restore@")
        ]
        self.assertEqual(len(restore_steps), 1)
        release_key = restore_steps[0].get("with", {}).get("key", "")
        self.assertTrue(
            release_key.startswith("linux-release-go-"),
            f"unexpected Linux release Go cache key: {release_key!r}",
        )

        # Ensure release build-linux does not re-run duplicate CI test/vet/check suites.
        step_names = [step.get("name", "") for step in linux_job["steps"]]
        self.assertNotIn("Vet and test Go backend", step_names)
        self.assertNotIn("Check, test & build web frontend", step_names)

        # Cross-check CI warm-linux-release-cache job shares the exact same primary cache key.
        self.assertIn("warm-linux-release-cache", self.ci_jobs)
        warm_job = self.ci_jobs["warm-linux-release-cache"]
        self.assertIn("github.event_name != 'pull_request'", warm_job["if"])

        warm_restore_steps = [
            step
            for step in warm_job["steps"]
            if str(step.get("uses", "")).startswith("actions/cache/restore@")
        ]
        warm_save_steps = [
            step
            for step in warm_job["steps"]
            if str(step.get("uses", "")).startswith("actions/cache/save@")
        ]
        self.assertGreaterEqual(len(warm_restore_steps), 1)
        self.assertEqual(len(warm_save_steps), 1)
        for step in warm_restore_steps + warm_save_steps:
            self.assertEqual(
                step.get("with", {}).get("key"),
                release_key,
                f"CI warm-linux-release-cache key must match release.yml key ({release_key!r})",
            )

        if yaml is not None:
            parsed_ci = yaml.safe_load(self.ci_raw_text)
            self.assertIsInstance(parsed_ci, dict)
            self.assertIn("warm-linux-release-cache", parsed_ci.get("jobs", {}))

    def test_warm_cache_probe_uses_same_paths_as_save_and_release_restore(self):
        # R2-L-06: actions/cache derives the cache version from the exact path
        # strings, so a probe with a different path can never hit.
        warm_steps = self.ci_jobs["warm-linux-release-cache"]["steps"]
        names = [step.get("name", "") for step in warm_steps]
        probe_idx = names.index("Check if Linux release Go cache is already warm")
        setup_idx = names.index("Setup Go")
        self.assertLess(setup_idx, probe_idx, "setup-go must run before the probe to provide GOMODCACHE/GOCACHE")
        self.assertEqual(warm_steps[setup_idx].get("if", ""), "", "setup-go must run unconditionally")

        probe = warm_steps[probe_idx]
        self.assertEqual(probe.get("with", {}).get("lookup-only"), "true")
        probe_path = probe.get("with", {}).get("path", "")
        self.assertIn("steps.setup-go.outputs.GOMODCACHE", probe_path)

        save_steps = [s for s in warm_steps if str(s.get("uses", "")).startswith("actions/cache/save@")]
        self.assertEqual(len(save_steps), 1)
        self.assertEqual(probe_path, save_steps[0].get("with", {}).get("path"))

        release_restore = [
            s
            for s in self.jobs["build-linux"]["steps"]
            if str(s.get("uses", "")).startswith("actions/cache/restore@")
        ]
        self.assertEqual(len(release_restore), 1)
        self.assertEqual(probe_path, release_restore[0].get("with", {}).get("path"))


if __name__ == "__main__":
    unittest.main()
