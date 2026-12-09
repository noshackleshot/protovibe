#!/usr/bin/env python3
"""Build and run Proto on loopback with isolated local state."""

import argparse
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parents[1]
DATA = ROOT / "data" / "local"


def master_token():
    path = DATA / "secrets.json"
    if not path.exists():
        # Publish a complete file atomically without replacing a concurrent launcher's token.
        with tempfile.NamedTemporaryFile(mode="w", dir=DATA) as temporary:
            json.dump({"ingest_token": secrets.token_hex(32)}, temporary)
            temporary.flush()
            try:
                os.link(temporary.name, path)
            except FileExistsError:
                pass

    with open(path, opener=no_follow) as source:
        os.fchmod(source.fileno(), 0o600)
        token = json.load(source)["ingest_token"]
    if not isinstance(token, str) or len(token) != 64 or any(
        char not in "0123456789abcdef" for char in token
    ):
        raise ValueError("Invalid local token")
    return token


def no_follow(path, flags):
    return os.open(path, flags | os.O_NOFOLLOW)


def check_port(port):
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as listener:
            listener.bind(("127.0.0.1", port))
    except OSError:
        raise SystemExit(f"Cannot bind 127.0.0.1:{port}. Choose a free port.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=8137)
    args = parser.parse_args()
    if not 1 <= args.port <= 65535:
        parser.error("--port must be between 1 and 65535")
    check_port(args.port)

    go = shutil.which("go") or "/opt/homebrew/bin/go"
    if not os.access(go, os.X_OK):
        raise SystemExit("Go was not found on PATH or at /opt/homebrew/bin/go.")

    if DATA.is_symlink() or DATA.parent.is_symlink():
        raise SystemExit("The local data directory must be inside this source tree.")
    DATA.mkdir(mode=0o700, parents=True, exist_ok=True)
    DATA.chmod(0o700)
    try:
        token = master_token()
    except (OSError, ValueError, KeyError, TypeError):
        raise SystemExit("Could not load or create the private local secrets.json.")

    settings = {
        "LISTEN": f"127.0.0.1:{args.port}",
        "BASE_URL": f"http://127.0.0.1:{args.port}",
        "CONTENT_URL": f"http://localhost:{args.port}",
        "DB_PATH": str(DATA / "proto.db"),
        "DATA_DIR": str(DATA),
    }
    env = {
        key: value
        for key, value in os.environ.items()
        if key not in settings
        and key not in {"INGEST_TOKEN", "MAX_BUNDLE_MB"}
        and not key.startswith(("NTFY", "RYBBIT"))
    }
    env["GOWORK"] = "off"
    binary = DATA / "proto"
    # Place the completed executable atomically so another launch can still build safely.
    with tempfile.TemporaryDirectory(dir=DATA) as build_dir:
        built = Path(build_dir) / "proto"
        result = subprocess.run([go, "build", "-mod=readonly", "-o", built, "./cmd/protovibe"], cwd=ROOT, env=env)
        if result.returncode:
            raise SystemExit(result.returncode)
        built.replace(binary)

    check_port(args.port)
    env.update(settings, INGEST_TOKEN=token)
    os.chdir(ROOT)
    os.execve(binary, [str(binary)], env)


if __name__ == "__main__":
    main()
