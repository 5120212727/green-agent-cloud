"""gRPC AgentRuntime servicer: the remote control surface of the Runtime.

Implements the RPCs from ``proto/agent_runtime.proto``:

- ``ExecuteRun`` streams a run's events back to the caller until the run
  reaches a terminal state, then closes with OK.
- ``ExecuteGuarded`` registers first and waits for Worker admission.
- ``CancelRun`` sets a per-run cancellation flag (observed as a
  ``run.cancelled`` event on the ExecuteRun stream) and returns immediately.

The servicer keeps a registry of in-flight runs so ``CancelRun`` can reach a
run it did not start. Each ``ExecuteRun`` runs in its own thread; the run loop
polls the cancellation flag via the ``stop`` callback, so a cancel takes effect
at the next cancellation checkpoint without killing the worker thread.
"""

from __future__ import annotations

import logging
import threading
import time
from collections.abc import Iterator

import grpc

from agent.llm import Provider
from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2 as pb
from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2_grpc as pbgrpc
from runtime.server.runner import execute

log = logging.getLogger("runtime.server.service")


HANDSHAKE_TIMEOUT = 8.0


def _receive(
    requests: Iterator[pb.RunRequest],
    context: grpc.ServicerContext,
    cancelled: threading.Event | None = None,
    *,
    human: bool = False,
) -> pb.RunRequest:
    """Abort the RPC to unblock its synchronous iterator on timeout."""
    ready = threading.Event()
    message = None

    def read() -> None:
        nonlocal message
        try:
            message = next(requests, None)
        except grpc.RpcError:
            pass
        finally:
            ready.set()

    deadline = time.monotonic() + (1800 if human else HANDSHAKE_TIMEOUT)
    threading.Thread(target=read, daemon=True, name="guarded-recv").start()
    while not ready.wait(0.05):
        if not context.is_active() or (cancelled and cancelled.is_set()):
            context.abort(grpc.StatusCode.CANCELLED, "admission cancelled")
        if time.monotonic() >= deadline:
            context.abort(
                grpc.StatusCode.DEADLINE_EXCEEDED, "admission timeout"
            )
    if message is None:
        context.abort(grpc.StatusCode.CANCELLED, "missing confirmation")
        raise RuntimeError("missing confirmation")
    return message


class AgentRuntimeService(pbgrpc.AgentRuntimeServicer):
    """Serves AgentRuntime over gRPC, delegating each run to the agent loop."""

    def __init__(
        self,
        *,
        auto_approve: bool = False,
        multi_agent: bool = False,
        max_runs: int = 8,
        max_streams: int = 8,
    ) -> None:
        self._auto_approve = auto_approve
        self._multi_agent = multi_agent
        self._max_runs = max_runs
        self._stream_slots = threading.BoundedSemaphore(max_streams)
        self._provider: Provider | None = None
        self._provider_lock = threading.Lock()
        # run_id -> threading.Event; set by CancelRun, polled by the loop.
        self._cancels: dict[str, threading.Event] = {}
        self._cancels_lock = threading.Lock()

    # -- provider ----------------------------------------------------------

    def _get_provider(self, model: str) -> Provider:
        """Cache a template and return a new provider for every run."""
        with self._provider_lock:
            if self._provider is None:
                from runtime.server.runner import build_provider

                self._provider = build_provider()
            return self._provider.for_run(model)

    # -- registry ----------------------------------------------------------

    def _register(self, run_id: str) -> threading.Event:
        event = threading.Event()
        with self._cancels_lock:
            if run_id in self._cancels:
                raise ValueError(f"run {run_id} is already active")
            if len(self._cancels) >= self._max_runs:
                raise OverflowError("Runtime at capacity")
            self._cancels[run_id] = event
        return event

    def _unregister(self, run_id: str) -> None:
        with self._cancels_lock:
            self._cancels.pop(run_id, None)

    # -- RPC handlers ------------------------------------------------------

    def ExecuteRun(
        self, request: pb.RunRequest, context: grpc.ServicerContext
    ) -> Iterator[pb.RunEvent]:
        """Start a run and stream its events until a terminal state."""
        # A slow reader can hold an RPC worker after its Agent has exited.
        # Never wait for admission on a worker needed by CancelRun.
        if not self._stream_slots.acquire(blocking=False):
            context.abort(
                grpc.StatusCode.RESOURCE_EXHAUSTED, "Too many active streams"
            )
            return
        try:
            yield from self._execute_run(request, context)
        finally:
            self._stream_slots.release()

    def ExecuteGuarded(
        self,
        request_iterator: Iterator[pb.RunRequest],
        context: grpc.ServicerContext,
    ) -> Iterator[pb.RunEvent]:
        if not self._stream_slots.acquire(blocking=False):
            context.abort(
                grpc.StatusCode.RESOURCE_EXHAUSTED, "Too many active streams"
            )
            return
        try:
            request = _receive(request_iterator, context)
            if not request.interactive_approval:
                context.abort(
                    grpc.StatusCode.FAILED_PRECONDITION,
                    "guarded execution requires interactive approval",
                )
                return
            yield from self._execute_run(request, context, request_iterator)
        finally:
            self._stream_slots.release()

    def _execute_run(
        self,
        request: pb.RunRequest,
        context: grpc.ServicerContext,
        confirmations: Iterator[pb.RunRequest] | None = None,
    ) -> Iterator[pb.RunEvent]:
        run_id = request.run_id or ""
        if not run_id:
            context.abort(
                grpc.StatusCode.INVALID_ARGUMENT, "run_id is required"
            )
            return

        worker_started = threading.Event()
        try:
            cancel_event = self._register(run_id)
        except OverflowError as error:
            context.abort(grpc.StatusCode.RESOURCE_EXHAUSTED, str(error))
            return
        except ValueError as error:
            context.abort(grpc.StatusCode.ALREADY_EXISTS, str(error))
            return
        try:
            if confirmations is not None:
                context.send_initial_metadata(
                    (
                        ("registered", run_id),
                        ("tool-ack", "v1"),
                        ("approval-bridge", "v1"),
                    )
                )
                confirmation = _receive(confirmations, context, cancel_event)
                if (
                    confirmation.tool_event_id
                    or confirmation.approval_event_id
                    or confirmation.approval_decision
                ):
                    context.abort(
                        grpc.StatusCode.INVALID_ARGUMENT,
                        "unexpected tool confirmation during startup",
                    )
                    return
                if (
                    confirmation.run_id != run_id
                    or cancel_event.is_set()
                    or not context.is_active()
                ):
                    context.abort(grpc.StatusCode.CANCELLED, "run not admitted")
                    return
            provider = self._get_provider(request.model)

            from runtime.server.runner import build_registry

            registry = build_registry(request.workspace or ".")

            def authorize(event_id: str) -> None:
                assert confirmations is not None
                ack = _receive(confirmations, context, cancel_event)
                if ack != pb.RunRequest(run_id=run_id, tool_event_id=event_id):
                    context.abort(
                        grpc.StatusCode.INVALID_ARGUMENT,
                        "wrong tool confirmation",
                    )

            def decide(event_id: str) -> bool:
                assert confirmations is not None
                ack = _receive(confirmations, context, cancel_event, human=True)
                if ack.approval_decision not in {
                    "approved",
                    "rejected",
                } or ack != pb.RunRequest(
                    run_id=run_id,
                    approval_event_id=event_id,
                    approval_decision=ack.approval_decision,
                ):
                    context.abort(
                        grpc.StatusCode.INVALID_ARGUMENT,
                        "wrong approval decision",
                    )
                return ack.approval_decision == "approved"

            events: Iterator[pb.RunEvent] = execute(
                decide=decide
                if confirmations is not None and request.interactive_approval
                else None,
                authorize=authorize if confirmations is not None else None,
                run_id=run_id,
                task_id=request.task_id,
                workspace=request.workspace or ".",
                prompt=request.prompt,
                model=provider.model,
                max_steps=request.max_steps,
                provider=provider,
                registry=registry,
                auto_approve=self._auto_approve,
                multi_agent=self._multi_agent,
                stop=cancel_event.is_set,
                disconnected=lambda: not context.is_active(),
                worker_started=worker_started,
                on_finished=lambda: self._unregister(run_id),
            )
            yield from events
        finally:
            # After startup only the producer owns the slot, even if this
            # stream is closed before the current model/tool call returns.
            if not worker_started.is_set():
                self._unregister(run_id)

    def CancelRun(
        self, request: pb.CancelRunRequest, context: grpc.ServicerContext
    ) -> pb.CancelRunResponse:
        """Request cancellation of an in-flight run."""
        with self._cancels_lock:
            event = self._cancels.get(request.run_id)
        if event is None:
            return pb.CancelRunResponse(accepted=False)
        event.set()
        log.info(
            "cancel requested for run %s: %s", request.run_id, request.reason
        )
        return pb.CancelRunResponse(accepted=True)
