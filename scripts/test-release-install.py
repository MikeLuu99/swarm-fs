#!/usr/bin/env python3
"""Test release install and update against local fixtures."""
import hashlib
import os
from pathlib import Path
import platform
import shutil
import subprocess
import tarfile
import tempfile


REPO = Path(__file__).resolve().parent.parent
TAG1 = "v0.1.0"
TAG2 = "v0.2.0"


def run(args, *, env, cwd, want_error=None):
    result = subprocess.run(args, env=env, cwd=cwd, capture_output=True, text=True)
    if want_error:
        assert result.returncode != 0 and want_error in result.stderr, result
    else:
        assert result.returncode == 0, result
    return result


def make_fixture(root, tag, os_name, arch):
    name = f"swarm-fs_{tag}_{os_name}_{arch}"
    package = root / name
    (package / "dashboard" / "dist").mkdir(parents=True)
    (package / "dashboard" / "dist" / "index.html").write_text("<html>Test dashboard</html>")
    shutil.copy(REPO / "scripts/install.sh", package)
    subprocess.run(["go", "build", "-ldflags", f"-X main.releaseVersion={tag}",
                    "-o", package / "swarm-fs", "."], cwd=REPO, check=True)
    download_dir = root / "downloads" / tag
    download_dir.mkdir(parents=True)
    archive = download_dir / f"{name}.tar.gz"
    with tarfile.open(archive, "w:gz") as tar:
        tar.add(package, arcname=name)
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    manifest = download_dir / "SHA256SUMS"
    manifest.write_text(f"{digest}  ./{archive.name}\n")
    return manifest


def main():
    os_name = platform.system().lower()
    arch = {"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}.get(platform.machine())
    if os_name not in ("darwin", "linux") or not arch:
        print("skip release fixture on unsupported platform")
        return
    with tempfile.TemporaryDirectory(prefix="swarm-release-test-") as directory:
        root = Path(directory).resolve()
        tools = root / "tools"
        tools.mkdir()
        curl = tools / "curl"
        curl.write_text("""#!/usr/bin/env python3
import os
from pathlib import Path
import shutil
import sys

args = sys.argv[1:]
url = args[-1]
repo = "https://github.com/MikeLuu99/swarm-fs/releases"
root = Path(os.environ["SWARM_TEST_RELEASES"])
if url == repo + "/latest":
    print(repo + "/tag/" + (root / "latest").read_text().strip(), end="")
else:
    assert url.startswith(repo + "/download/")
    file = root / url.removeprefix(repo + "/download/")
    shutil.copyfile(file, args[args.index("-o") + 1])
""")
        curl.chmod(0o700)
        install = root / "install"
        bin_dir = root / "bin"
        exe = bin_dir / "swarm-fs"
        env = dict(os.environ, PATH=f"{tools}{os.pathsep}{os.environ['PATH']}",
                   SWARM_FS_INSTALL_DIR=str(install), SWARM_FS_BIN_DIR=str(bin_dir),
                   SWARM_TEST_RELEASES=str(root / "downloads"))
        make_fixture(root, TAG1, os_name, arch)
        checksum2 = make_fixture(root, TAG2, os_name, arch)
        latest = root / "downloads" / "latest"
        latest.write_text(TAG1)
        bootstrap = ["sh", REPO / "scripts/install.sh"]

        bin_dir.mkdir()
        exe.write_text("unmanaged executable")
        run(bootstrap, env=env, cwd=root, want_error="unmanaged file")
        assert exe.read_text() == "unmanaged executable"
        exe.unlink()

        run(bootstrap, env=env, cwd=root)
        first = exe.resolve()
        assert run([exe, "--version"], env=env, cwd=root).stdout.strip() == TAG1
        bundled_assets = str(first.parent / "dashboard" / "dist")
        assert bundled_assets in run([exe, "dashboard", "-h"], env=env, cwd=root).stderr
        latest.write_text(TAG2)
        check = run([exe, "update", "--check"], env=env, cwd=root)
        assert TAG1 in check.stdout and TAG2 in check.stdout and exe.resolve() == first
        saved_checksum = checksum2.read_text()
        checksum2.write_text("0" * 64 + saved_checksum[64:])
        run([exe, "update"], env=env, cwd=root, want_error="checksum mismatch")
        assert exe.resolve() == first and not (install / "releases" / TAG2).exists()
        assert not (install / ".install-lock").exists()
        checksum2.write_text(saved_checksum)
        run([exe, "update"], env=env, cwd=root)
        assert run([exe, "version"], env=env, cwd=root).stdout.strip() == TAG2
        assert first.is_file() and exe.resolve() != first
        run([exe, "update", "--version", TAG1], env=env, cwd=root)
        assert exe.resolve() == first
        assert run([exe, "version"], env=env, cwd=root).stdout.strip() == TAG1
    print("Verified release install, dashboard lookup, version check, checksum rejection, update, and version switch.")


if __name__ == "__main__":
    main()
