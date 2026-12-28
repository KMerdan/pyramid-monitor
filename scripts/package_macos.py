"""Build private, reproducible macOS release archives. No network or deployment."""

import argparse
import gzip
import hashlib
import io
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
COMMANDS = ("monitor", "monitord", "monitorctl")


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def build(version, arch, output):
    if not re.fullmatch(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", version):
        raise ValueError("use vMAJOR.MINOR.PATCH")
    name = f"pyramid-monitor-{version}-darwin-{arch}"
    output.mkdir(mode=0o700, parents=True, exist_ok=True)
    archive = output / (name + ".tar.gz")
    checksum = output / (archive.name + ".sha256")
    if archive.exists() or checksum.exists():
        raise FileExistsError("release output already exists")
    env = dict(os.environ, GOWORK="off", GOPROXY="off", GOOS="darwin", GOARCH=arch, CGO_ENABLED="0")
    flags = "-s -w -buildid= -X github.com/KMerdan/pyramid-monitor/internal/version.Number=" + version
    with tempfile.TemporaryDirectory(dir=output) as temp:
        files = {}
        for cmd in COMMANDS:
            path = Path(temp) / cmd
            subprocess.run(
                ["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                 "-ldflags", flags, "-o", str(path), "./cmd/" + cmd],
                cwd=ROOT, env=env, check=True,
            )
            files[cmd] = path.read_bytes()
        files["SHA256SUMS"] = "".join(f"{sha256(b)}  {k}\n" for k, b in files.items()).encode()
        files["README.md"] = (ROOT / "packaging/macos/README.md").read_bytes()
        files["LICENSE"] = (ROOT / "LICENSE").read_bytes()
        staged = Path(temp) / "build.tar.gz"
        with staged.open("xb") as raw, gzip.GzipFile(filename="", mode="wb", compresslevel=9, fileobj=raw, mtime=0) as gz:
            with tarfile.open(fileobj=gz, mode="w", format=tarfile.USTAR_FORMAT) as tar:
                for key, data in files.items():
                    info = tarfile.TarInfo(f"{name}/{key}")
                    info.size = len(data)
                    info.mode = 0o700 if key in COMMANDS else 0o600
                    tar.addfile(info, io.BytesIO(data))
        line = f"{sha256(staged.read_bytes())}  {archive.name}\n"
        os.link(staged, archive)
        with checksum.open("x", encoding="ascii") as target:
            target.write(line)
        print(line, end="")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version")
    parser.add_argument("--arch", choices=("arm64", "amd64", "both"), default="both")
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    for arch in (("arm64", "amd64") if args.arch == "both" else (args.arch,)):
        build(args.version, arch, args.output.resolve())


if __name__ == "__main__":
    main()
