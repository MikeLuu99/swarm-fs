#!/usr/bin/env python3
"""Exercise the actual worker filters and cleanup with disposable local fixtures."""

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent


class WorkerScriptsTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which("jq"), "jq is required for runtime target checks")
    def test_runtime_targets_accept_unused_projects_without_roles(self):
        for source in ("deploy/fly/entrypoint.sh", "internal/localhost/host.go"):
            expression = re.search(r"targets=\$\(jq -r '([^']+)'", (ROOT / source).read_text()).group(1)
            for roles in ("omitted", None, {}, {"empty": None}, {"empty": []}):
                with self.subTest(source=source, roles=roles):
                    unused = {"StateRoot": "/srv/juicefs/team/state"}
                    if roles != "omitted":
                        unused["Roles"] = roles
                    policy = {"Projects": {"unused": unused, "active": {"Roles": {"editor": [
                        {"Target": "/project/code"}, {"Target": "/project/code"}]}}}}
                    result = subprocess.run(["jq", "-r", expression], input=json.dumps(policy),
                                            text=True, capture_output=True, check=True)
                    self.assertEqual(result.stdout.splitlines(), ["/project/code", "/project/state"])

    @unittest.skipUnless(shutil.which("jq"), "jq is required for policy delivery checks")
    def test_policy_delivery_uses_the_mounted_policy(self):
        source = (ROOT / "internal/localhost/host.go").read_text().split("func PublishPolicy(", 1)[1]
        script = re.search(r"script := `([^`]+)`", source).group(1)
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            policy_dir, runtime, agent = root / "policy", root / "runtime", root / "agent"
            for path in (policy_dir, runtime, agent):
                path.mkdir()
            script = script.replace("/run/anton-fs-policy", str(policy_dir))
            script = script.replace("/run/anton-fs", str(runtime)).replace("/srv/agent-runtime", str(agent))
            policy = json.dumps({"Projects": {"unused": {}, "active": {"Roles": {
                "editor": [{"Target": "/project/new"}]}}}}).encode()
            (policy_dir / "gateway.secret").write_bytes(policy)
            legacy = runtime / "gateway.json"
            legacy.write_text("unused file must stay unchanged")
            result = subprocess.run(["bash", "-ec", script], input=policy, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertTrue((agent / "project/new").is_dir())
            self.assertEqual(legacy.read_text(), "unused file must stay unchanged")
            self.assertEqual((policy_dir / "gateway.secret").read_bytes(), policy)
            result = subprocess.run(["bash", "-ec", script], input=b"different policy", capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual([p.name for p in runtime.iterdir()], ["gateway.json"])

    def test_cleanup_attempts_all_resources_and_preserves_failure(self):
        script = (ROOT / "scripts/test-linux.sh").read_text()
        cleanup = script[script.index("cleanup() {"):script.index("trap cleanup EXIT")]
        for original, docker_failure, expected in ((0, False, 0), (0, True, 1), (7, True, 7)):
            with self.subTest(original=original, docker_failure=docker_failure), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                disposable = root / "temporary"
                disposable.mkdir()
                mock = root / "docker"
                mock.write_text('#!/bin/sh\nprintf "%s\\n" "$3" >> "$CALLS"\n'
                                'if [ "$3" = data ] && [ "$FAIL_FIRST" = 1 ]; then exit 1; fi\n')
                mock.chmod(0o700)
                calls = root / "calls"
                env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"],
                           CALLS=str(calls), FAIL_FIRST=str(int(docker_failure)), DISPOSABLE=str(disposable))
                body = 'set -euo pipefail\ncache_data=data\ncache_blocks=blocks\ntempdir=$DISPOSABLE\n'
                body += cleanup + f'trap cleanup EXIT\nexit {original}\n'
                result = subprocess.run(["bash", "-c", body], env=env, capture_output=True)
                self.assertEqual(result.returncode, expected, result.stderr)
                self.assertEqual(calls.read_text().splitlines(), ["data", "blocks"])
                self.assertFalse(disposable.exists())


if __name__ == "__main__":
    unittest.main()
