#!/usr/bin/env python3
"""Regenerate the Python gRPC stubs from ``proto/agent_runtime.proto``.

The generated ``*_pb2.py`` / ``*_pb2_grpc.py`` / ``*_pb2.pyi`` are checked in
(they are importable without a protoc toolchain), but this script reproduces
them from the contract when it changes.

Usage::

    python runtime/server/gen/generate.py
"""

from __future__ import annotations

import shutil
import subprocess
from pathlib import Path

GEN_DIR = Path(__file__).resolve().parent
# runtime/server/gen -> runtime/server -> runtime -> repo root
PROTO_DIR = GEN_DIR.parents[2] / "proto"
PROTO_FILE = PROTO_DIR / "agent_runtime.proto"
OUT_DIR = GEN_DIR / "agentruntime" / "v1"


def main() -> int:
    shutil.rmtree(OUT_DIR, ignore_errors=True)
    OUT_DIR.mkdir(parents=True, exist_ok=True)
    result = subprocess.run(
        [
            "python",
            "-m",
            "grpc_tools.protoc",
            "-I",
            str(PROTO_DIR),
            "--python_out",
            str(OUT_DIR),
            "--grpc_python_out",
            str(OUT_DIR),
            "--pyi_out",
            str(OUT_DIR),
            str(PROTO_FILE),
        ],
        check=False,
    )
    if result.returncode != 0:
        return result.returncode

    # The generated grpc module imports `agent_runtime_pb2` as a top-level
    # module; rewrite it to a relative import so the package is self-contained.
    grpc_file = OUT_DIR / "agent_runtime_pb2_grpc.py"
    text = grpc_file.read_text(encoding="utf-8")
    grpc_file.write_text(
        text.replace(
            "import agent_runtime_pb2 as agent__runtime__pb2",
            "from . import agent_runtime_pb2 as agent__runtime__pb2",
        ),
        encoding="utf-8",
    )
    # Mark each level of the package so it imports cleanly (the generated
    # files live in a sub-package; the top-level `gen` package has its own
    # `__init__.py` checked in).
    (OUT_DIR / "__init__.py").touch()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
