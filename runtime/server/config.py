"""Configuration for the Python Agent Runtime gRPC server.

Mirrors the control plane's ``server/internal/config``: environment variables
with sensible local-development defaults. The model provider settings
(``API_KEY``/``BASE_URL``/``MODEL``) are read from the workspace ``config.py``
by :func:`agent.llm.create_provider`, exactly like the CLI.
"""

from __future__ import annotations

import os
from dataclasses import dataclass


@dataclass(frozen=True)
class ServerConfig:
    """Knobs for the gRPC server."""

    listen_addr: str = "localhost:50051"
    auto_approve: bool = False
    multi_agent: bool = False
    max_workers: int = 16
    max_runs: int = 8
    max_streams: int = 8

    def __post_init__(self) -> None:
        if not 0 < self.max_streams < self.max_workers:
            raise ValueError(
                "require 0 < RUNTIME_MAX_STREAMS < RUNTIME_MAX_WORKERS"
            )
        if not 0 < self.max_runs < self.max_workers:
            raise ValueError(
                "require 0 < RUNTIME_MAX_RUNS < RUNTIME_MAX_WORKERS"
            )


def load() -> ServerConfig:
    """Read configuration from the environment, applying defaults."""
    workers = _getint("RUNTIME_MAX_WORKERS", 16)
    return ServerConfig(
        listen_addr=_getenv("RUNTIME_LISTEN_ADDR", "localhost:50051"),
        auto_approve=(
            _getenv("RUNTIME_AUTO_APPROVE", "") in {"1", "true", "yes"}
        ),
        multi_agent=(
            _getenv("RUNTIME_MULTI_AGENT", "") in {"1", "true", "yes"}
        ),
        max_workers=workers,
        max_streams=_getint("RUNTIME_MAX_STREAMS", min(8, workers - 1)),
        max_runs=_getint("RUNTIME_MAX_RUNS", min(8, workers - 1)),
    )


def _getenv(key: str, fallback: str) -> str:
    value = os.environ.get(key)
    return value if value else fallback


def _getint(key: str, fallback: int) -> int:
    value = os.environ.get(key)
    if not value:
        return fallback
    try:
        return int(value)
    except ValueError:
        return fallback
