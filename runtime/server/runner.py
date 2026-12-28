"""Bridge the gRPC RunRequest to the agent loop and back to protobuf events.

The gRPC server needs three things that the local CLI gets for free from
``start.py``: a model provider, a tool registry, and a permission policy.
:mod:`runtime.server.runner` owns that wiring so the servicer stays a thin
transport. It turns one ``RunRequest`` into:

- a configured :class:`~agent.llm.Provider`,
- a tool :class:`~agent.tools.Environment` + registry scoped to the run's
  workspace,
- a :class:`~agent.permissions.Permissions` policy (remote runs are
  non-interactive, so anything the policy cannot resolve locally is denied
  rather than prompting),
- and an :class:`~runtime.agent_core.sink.EventSink` that funnels the run's
  structured :class:`~runtime.agent_core.domain.AgentEvent` records into
  protobuf ``RunEvent`` messages.

The public entry point is :func:`execute`, a generator that yields ``RunEvent``
protobuf messages until the run reaches a terminal state.
"""

from __future__ import annotations

import json
import logging
import queue
import threading
from collections.abc import Callable, Iterator

from agent.agent import AgentError, run_agent
from agent.llm import Provider, create_provider
from agent.permissions import Decision, Permissions
from agent.tools import Environment, Tool, load_tools
from agent.workspace import Workspace
from runtime.agent_core.domain import AgentEvent, EventType
from runtime.agent_core.sink import EventSink
from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2 as pb

log = logging.getLogger("runtime.server.runner")

# A remote run is non-interactive: there is no console to answer an approval
# prompt. The policy below denies anything that would otherwise ask, which
# keeps dangerous/uncertain side effects from running unattended while still
# letting the model use the safe, recoverable tools inside a git workspace.


class _SinkAdapter(EventSink):
    """Pushes each domain event across the live gRPC event queue."""

    def __init__(
        self, events: queue.Queue[AgentEvent | BaseException | None]
    ) -> None:
        self.events = events
        self.last_sequence = 0
        self.last_event: AgentEvent | None = None

    def emit(self, event: AgentEvent) -> None:
        self.last_sequence = event.sequence
        self.last_event = event
        self.events.put(event)


def _event_to_proto(event: AgentEvent) -> pb.RunEvent:
    """Map one domain ``AgentEvent`` to its protobuf ``RunEvent`` twin.

    The field names and semantics match ``AgentEvent.to_dict()`` exactly (see
    the proto contract); ``payload`` is the JSON object serialized to bytes.
    """
    return pb.RunEvent(
        event_id=event.id,
        run_id=event.run_id,
        sequence=event.sequence,
        event_type=event.event_type.value,
        step_id=event.step_id or "",
        payload=json.dumps(event.payload, ensure_ascii=False).encode("utf-8"),
        created_at=event.created_at,
    )


def _deny_prompt(description: str) -> Decision:
    log.warning(
        "approval required but run is non-interactive; denying: %s", description
    )
    return Decision.DENY


def execute(
    *,
    run_id: str,
    task_id: str,
    workspace: str,
    prompt: str,
    model: str,
    max_steps: int,
    provider: Provider,
    registry: dict[str, Tool],
    auto_approve: bool = False,
    stop: Callable[[], bool] | None = None,
) -> Iterator[pb.RunEvent]:
    """Run one task and yield its events as protobuf ``RunEvent`` messages.

    ``provider`` and ``registry`` are pre-built by the caller so the gRPC
    server can share a single provider across runs (and, later, bound
    concurrency). The sink captures events as they are emitted and each is
    converted to protobuf and yielded; the generator ends when the run
    reaches a terminal state or the loop raises. ``stop`` is polled before
    each step; returning True cancels the run (``run.cancelled`` is emitted).
    """
    workspace_obj = Workspace(workspace)
    permissions = Permissions(
        workspace_obj,
        _deny_prompt,
        auto_approve=auto_approve,
    )

    events: queue.Queue[AgentEvent | BaseException | None] = queue.Queue()
    sink = _SinkAdapter(events)

    def run() -> None:
        try:
            run_agent(
                prompt,
                provider=provider,
                registry=registry,
                permissions=permissions,
                max_steps=max_steps or 30,
                run_id=run_id,
                sink=sink,
                stop=stop,
            )
        except AgentError as error:
            # Expected run failures already have a structured terminal event.
            # Report a bare AgentError to the gRPC transport as a failure.
            # Expected failures already emitted a structured terminal event.
            log.info("run %s ended: %s", run_id, error)
        except BaseException as error:  # noqa: BLE001 - worker boundary
            log.exception("run %s crashed", run_id)
            terminal = {
                EventType.RUN_COMPLETED,
                EventType.RUN_FAILED,
                EventType.RUN_CANCELLED,
            }
            if (
                sink.last_event is None
                or sink.last_event.event_type not in terminal
            ):
                events.put(
                    AgentEvent(
                        run_id=run_id,
                        sequence=sink.last_sequence + 1,
                        event_type=EventType.RUN_FAILED,
                        payload={
                            "error": str(error),
                            "error_type": type(error).__name__,
                        },
                    )
                )
        finally:
            events.put(None)

    worker = threading.Thread(
        target=run, name=f"agent-run-{run_id}", daemon=True
    )
    worker.start()
    while True:
        item = events.get()
        if item is None:
            return
        if isinstance(item, BaseException):
            raise item
        yield _event_to_proto(item)


def build_provider(model: str | None = None) -> Provider:
    """Create a provider, optionally overriding the configured model."""
    provider = create_provider(log=lambda text: log.warning(text))
    if model:
        provider.model = model
    return provider


def build_registry(workspace: str) -> dict[str, Tool]:
    """Load the tool registry scoped to a workspace root."""
    env = Environment(Workspace(workspace))
    return load_tools(env)
