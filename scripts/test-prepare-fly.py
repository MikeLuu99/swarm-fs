#!/usr/bin/env python3
"""Checks that deployment packaging preserves scope and keeps credentials private."""

import base64
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("prepare_fly", Path(__file__).with_name("prepare-fly.py"))
prepare = importlib.util.module_from_spec(spec)
spec.loader.exec_module(prepare)


class BundleTests(unittest.TestCase):
    def setUp(self):
        self.env = dict(META_URL="postgres://user@example.invalid/db?sslmode=verify-full",
                        META_PASSWORD="quotes' dollars$ `literal`", R2_ENDPOINT="https://example.r2.cloudflarestorage.com",
                        R2_BUCKET="example", ACCESS_KEY="access", SECRET_KEY="secret", JUICEFS_VOLUME="anton-fs",
                        JUICEFS_MOUNTPOINT="/old/mount", UNRELATED_SECRET="do-not-export")
        self.cfg = json.loads((Path(__file__).resolve().parent.parent / "config/gateway.example.json").read_text())
        for user in self.cfg["Users"].values():
            user["PublicKeys"] = ["ssh-ed25519 example-public-key"]
        for project in self.cfg["Projects"].values():
            project.update(Root="/old/mount/team/data", RunsRoot="/old/mount/team/runs")

    def test_secrets_round_trip_and_scopes(self):
        bundle = prepare.make_bundle(self.env, self.cfg, b"private host key\n")
        settings = dict(line.split("=", 1) for line in bundle["dashboard.secret"].decode().splitlines())
        self.assertEqual(len(settings), 3)
        self.assertEqual(base64.b64decode(settings["ANTONFS_SSH_HOST_KEY"]), b"private host key\n")
        gateway = json.loads(base64.b64decode(settings["ANTONFS_GATEWAY_CONFIG"]))
        self.assertEqual(gateway["Projects"]["acme"]["Root"], "/srv/juicefs/team/data")
        self.assertEqual(gateway["Projects"]["acme"]["Roles"], self.cfg["Projects"]["acme"]["Roles"])
        self.assertEqual(gateway["Users"], self.cfg["Users"])
        self.assertEqual(gateway["Listen"], "0.0.0.0:2222")
        self.assertNotIn(b"UNRELATED_SECRET", bundle["storage.secret"])
        for name in ("ACCESS_KEY", "SECRET_KEY", "JUICEFS_VOLUME"):
            self.assertNotIn((name + "=").encode(), bundle["storage.secret"])
        # Shell quoting must preserve a password literally, without substitutions.
        result = subprocess.run(["bash", "-c", bundle["storage.secret"].decode() + '\nprintf %s "$META_PASSWORD"'],
                                capture_output=True, check=True)
        self.assertEqual(result.stdout.decode(), self.env["META_PASSWORD"])

    def test_mount_config_requires_no_format_credentials(self):
        for name in ("ACCESS_KEY", "SECRET_KEY", "JUICEFS_VOLUME"):
            del self.env[name]
        self.assertIn(b"R2_BUCKET=example\n", prepare.make_bundle(self.env, self.cfg, b"key")["storage.secret"])

    def test_cache_budgets_are_forwarded(self):
        self.env.update(JUICEFS_CACHE_SIZE_MB="512", JUICEFS_BUFFER_SIZE_MB="32", JUICEFS_MAX_READAHEAD_MB="4")
        bundle = prepare.make_bundle(self.env, self.cfg, b"key")
        for key in ("JUICEFS_CACHE_SIZE_MB", "JUICEFS_BUFFER_SIZE_MB", "JUICEFS_MAX_READAHEAD_MB"):
            self.assertIn(f"{key}={self.env[key]}\n".encode(), bundle["storage.secret"])

    def test_reject_scope_escape_and_volume_root(self):
        for path in ("/elsewhere/data", "/old/mount", "/old/mount/../escape", "/old/mount/team/./data"):
            with self.subTest(path=path):
                self.cfg["Projects"]["acme"]["Root"] = path
                with self.assertRaises(ValueError):
                    prepare.make_bundle(self.env, self.cfg, b"key")

    def test_optional_state_root_is_remapped(self):
        for state in (None, "", "/old/mount/team/state"):
            with self.subTest(state=state):
                project = self.cfg["Projects"]["acme"]
                if state is None:
                    project.pop("StateRoot", None)
                else:
                    project["StateRoot"] = state
                bundle = prepare.make_bundle(self.env, self.cfg, b"key")
                actual = json.loads(bundle["gateway.secret"])["Projects"]["acme"]
                if state:
                    self.assertEqual(actual["StateRoot"], "/srv/juicefs/team/state")
                else:
                    self.assertFalse(actual.get("StateRoot"))

    def test_reject_unsafe_state_root(self):
        for state in ("/elsewhere/state", "/old/mount", "/old/mount/../state", "/old/mount/team/./state"):
            with self.subTest(state=state):
                self.cfg["Projects"]["acme"]["StateRoot"] = state
                with self.assertRaises(ValueError):
                    prepare.make_bundle(self.env, self.cfg, b"key")

    def test_reject_password_in_url(self):
        self.env["META_URL"] = "postgres://user:password@example.invalid/db"
        with self.assertRaises(ValueError):
            prepare.make_bundle(self.env, self.cfg, b"key")

    def test_reject_credentials_and_unsafe_endpoints(self):
        for key, value in (
            ("META_URL", "postgres://user@example.invalid/db?password=do-not-print"),
            ("META_URL", "postgres://user@example.invalid/db?sslmode=require&%70assword=do-not-print"),
            ("R2_ENDPOINT", "https://{}@example.r2.cloudflarestorage.com".format(":".join(("access", "do-not-print")))),
            ("R2_ENDPOINT", "https://example.r2.cloudflarestorage.com?token=do-not-print"),
            ("R2_ENDPOINT", "https://example.r2.cloudflarestorage.com/path"),
        ):
            with self.subTest(key=key, value=value):
                env = dict(self.env, **{key: value})
                with self.assertRaises(ValueError) as raised:
                    prepare.make_bundle(env, self.cfg, b"key")
                self.assertNotIn("do-not-print", str(raised.exception))

    def test_source_errors_do_not_print_credentials(self):
        with tempfile.TemporaryDirectory() as directory:
            env = Path(directory) / "storage.secret"
            env.write_text("echo do-not-print-password >&2\nfalse\n")
            result = subprocess.run([sys.executable, str(Path(prepare.__file__)), "--env", str(env),
                                     "--gateway", "unused", "--host-key", "unused"], capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn(b"do-not-print-password", result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
