"""Start the Python Agent Runtime gRPC server.

Run with::

    python -m runtime.server

The server exposes the ``agentruntime.v1.AgentRuntime`` service (see
``proto/agent_runtime.proto``), streaming each run's events back to the Go
control plane. Model provider settings come from ``config.py`` at the repo
root (created by the CLI on first run), exactly like ``start.py``.
"""

from __future__ import annotations

import logging
import sys
from concurrent import futures

import grpc

from runtime.server.config import load
from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2_grpc
from runtime.server.service import AgentRuntimeService


def main(argv: list[str] | None = None) -> int:
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(name)s %(levelname)s %(message)s",
    )
    del argv  # no CLI flags yet; configuration is environment-driven.

    cfg = load()

    server = grpc.server(
        futures.ThreadPoolExecutor(max_workers=cfg.max_workers)
    )
    agent_runtime_pb2_grpc.add_AgentRuntimeServicer_to_server(  # type: ignore[no-untyped-call]
        AgentRuntimeService(
            auto_approve=cfg.auto_approve,
            multi_agent=cfg.multi_agent,
            max_runs=cfg.max_runs,
            max_streams=cfg.max_streams,
        ),
        server,
    )

    port = server.add_insecure_port(cfg.listen_addr)
    if port == 0:
        logging.error("failed to bind %s", cfg.listen_addr)
        return 1

    logging.info("Agent Runtime listening on %s", cfg.listen_addr)
    server.start()
    try:
        server.wait_for_termination()
    except KeyboardInterrupt:
        logging.info("shutting down")
        server.stop(grace=1.0)
    return 0


if __name__ == "__main__":
    sys.exit(main())
