"""Offline cargo builds on Windows runners (scripts/ci/cargo-offline.sh).

With a full rust-cache match, `cargo` still spent 12-18 s on "Updating crates.io index" on every
Windows build. The workflows probe whether the restored cache covers Cargo.lock and, if so, run
cargo offline, retrying online if that build fails.
"""

import os
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path

from test_release_workflow import REPO_ROOT, parse_workflow_jobs_stdlib

SCRIPT = REPO_ROOT / "scripts" / "ci" / "cargo-offline.sh"
WORKFLOWS = REPO_ROOT / ".github" / "workflows"


def step_index(steps, predicate, what):
    for i, step in enumerate(steps):
        if predicate(step):
            return i
    raise AssertionError(f"no step {what}")


class WorkflowWiringTest(unittest.TestCase):
    def check_job(self, steps, build_marker):
        cache = step_index(
            steps, lambda s: str(s.get("uses", "")).startswith("Swatinem/rust-cache@"), "rust-cache"
        )
        self.assertEqual(steps[cache].get("id"), "rust-cache")

        # rust-cache does not keep the crates.io index; without this the probe can never pass.
        index = step_index(
            steps, lambda s: str(s.get("uses", "")).startswith("actions/cache@"), "index cache"
        )
        index_with = steps[index].get("with", {})
        self.assertEqual(index_with.get("path"), "~/.cargo/registry/index")
        self.assertIn("hashFiles('desktop/Cargo.lock')", index_with.get("key", ""))
        self.assertTrue(index_with.get("restore-keys"), "index cache needs a prefix fallback")

        probe = step_index(steps, lambda s: "cargo-offline.sh probe" in s.get("run", ""), "probe")
        self.assertIn("steps.rust-cache.outputs.cache-hit == 'true", steps[probe].get("if", ""))
        self.assertIn("x86_64-pc-windows-msvc", steps[probe]["run"])
        self.assertEqual(steps[probe].get("shell"), "bash")

        build = step_index(steps, lambda s: build_marker in s.get("run", ""), build_marker)
        self.assertIn("cargo-offline.sh run", steps[build]["run"])
        self.assertEqual(steps[build].get("shell"), "bash")

        online = step_index(steps, lambda s: "cargo-offline.sh online" in s.get("run", ""), "online")
        self.assertEqual(steps[online].get("if"), "always()")

        self.assertLess(cache, index)
        self.assertLess(index, probe)
        self.assertLess(probe, build)
        self.assertLess(build, online)
        # Every cargo step runs before cargo is put back online; after it, only rust-cache's post
        # step runs cargo (to clean and save the cache), and it must not run offline.
        for later in steps[online + 1 :]:
            self.assertNotRegex(later.get("run", ""), r"\bcargo\b", later.get("name", ""))
        return build, online

    def test_release_windows_build_runs_offline_with_online_retry(self):
        text = (WORKFLOWS / "release.yml").read_text(encoding="utf-8")
        steps = parse_workflow_jobs_stdlib(text)["build-windows"]["steps"]
        self.check_job(steps, "cargo tauri build")

    def test_windows_test_job_retries_only_the_compile(self):
        text = (WORKFLOWS / "windows-tauri.yml").read_text(encoding="utf-8")
        steps = parse_workflow_jobs_stdlib(text)["test-windows"]["steps"]
        build, online = self.check_job(steps, "--no-run")
        tests = step_index(
            steps,
            lambda s: s.get("run", "").strip() == "cargo test --workspace --all-targets",
            "running the tests",
        )
        # A failing (or flaky) test must fail the job, never be retried.
        self.assertNotIn("cargo-offline.sh", steps[tests]["run"])
        # Same shell as the compile step, or cargo sees a new environment and rebuilds.
        self.assertEqual(steps[tests].get("shell"), steps[build].get("shell"))
        self.assertLess(build, tests)
        self.assertLess(tests, online)

    def test_shell_scripts_keep_lf_endings_for_git_bash(self):
        attrs = (REPO_ROOT / ".gitattributes").read_text(encoding="utf-8")
        self.assertIn("*.sh text eol=lf", attrs)


class ScriptBehaviourTest(unittest.TestCase):
    """Runs the script against a fake `cargo` and a temporary CARGO_HOME."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name)
        self.cargo_home = root / "cargo-home"
        self.cargo_home.mkdir()
        self.config = self.cargo_home / "config.toml"
        bin_dir = root / "bin"
        bin_dir.mkdir()
        fake = bin_dir / "cargo"
        # Exit status from FAKE_CARGO_STATUS; the arguments are recorded for assertions.
        fake.write_text(
            '#!/usr/bin/env bash\n'
            'echo "$*" >> "$FAKE_CARGO_LOG"\n'
            'exit "${FAKE_CARGO_STATUS:-0}"\n',
            encoding="utf-8",
        )
        fake.chmod(fake.stat().st_mode | stat.S_IXUSR)
        self.log = root / "cargo.log"
        self.env = {
            **os.environ,
            "CARGO_HOME": str(self.cargo_home),
            "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            "FAKE_CARGO_LOG": str(self.log),
        }

    def tearDown(self):
        self.tmp.cleanup()

    def run_script(self, *args, **env):
        return subprocess.run(
            ["bash", str(SCRIPT), *args],
            cwd=REPO_ROOT,
            env={**self.env, **env},
            capture_output=True,
            text=True,
        )

    def test_probe_goes_offline_when_the_lockfile_resolves_from_cache(self):
        res = self.run_script("probe", "desktop", "x86_64-pc-windows-msvc")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(self.config.read_text(), "[net]\noffline = true\n")
        cargo_args = self.log.read_text()
        for arg in ("metadata", "--locked", "--offline", "--filter-platform x86_64-pc-windows-msvc"):
            self.assertIn(arg, cargo_args)

    def test_probe_stays_online_when_the_cache_is_incomplete(self):
        res = self.run_script("probe", "desktop", "x86_64-pc-windows-msvc", FAKE_CARGO_STATUS="101")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("cargo stays online", res.stdout)
        self.assertFalse(self.config.exists())

    def test_probe_never_touches_an_existing_cargo_config(self):
        self.config.write_text("[build]\njobs = 2\n")
        res = self.run_script("probe", "desktop", "x86_64-pc-windows-msvc")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(self.config.read_text(), "[build]\njobs = 2\n")
        self.assertFalse(self.log.exists(), "must not even run the probe")
        self.run_script("online")
        self.assertEqual(self.config.read_text(), "[build]\njobs = 2\n")

    def test_run_retries_online_once_after_an_offline_failure(self):
        self.run_script("probe", "desktop", "x86_64-pc-windows-msvc")
        counter = Path(self.tmp.name) / "attempts"
        # Fails while the offline config exists, succeeds once it is gone.
        cmd = f'echo x >> "{counter}"; test ! -f "{self.config}"'
        res = self.run_script("run", "bash", "-c", cmd)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertEqual(counter.read_text().count("x"), 2)
        self.assertIn("retrying online", res.stdout)
        self.assertFalse(self.config.exists())

    def test_run_does_not_retry_when_cargo_was_online(self):
        counter = Path(self.tmp.name) / "attempts"
        res = self.run_script("run", "bash", "-c", f'echo x >> "{counter}"; exit 3')
        self.assertEqual(res.returncode, 3)
        self.assertEqual(counter.read_text().count("x"), 1)

    def test_run_reports_a_real_failure_after_the_retry(self):
        self.run_script("probe", "desktop", "x86_64-pc-windows-msvc")
        res = self.run_script("run", "bash", "-c", "exit 7")
        self.assertEqual(res.returncode, 7)

    def test_online_removes_only_its_own_config(self):
        self.run_script("probe", "desktop", "x86_64-pc-windows-msvc")
        self.assertTrue(self.config.exists())
        res = self.run_script("online")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertFalse(self.config.exists())
        self.assertEqual(list(self.cargo_home.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
