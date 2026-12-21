"""Event sinks: where structured run events go.

The Agent Runtime emits :class:`~runtime.agent_core.domain.AgentEvent`
objects through an :class:`EventSink`. This decouples the loop from any
specific frontend or transport:

- :class:`ConsoleEventSink` prints a compact line per event (CLI parity).
- :class:`MemoryEventSink` keeps events in a list for tests and assertions.
- A future ``SSEEventSink``/database sink plugs into the same protocol,
  which is how the Go control plane will receive real-time events.

Every sink preserves the ordering guarantee: events for a run arrive with a
monotonically increasing ``sequence``.
"""

from __future__ import annotations

from collections.abc import Callable
from typing import Protocol, runtime_checkable

from runtime.agent_core.domain import AgentEvent, EventType


@runtime_checkable
class EventSink(Protocol):
    """Receives structured events in emission order."""

    def emit(self, event: AgentEvent) -> None:
        """Handle one event; implementations must not reorder events."""


class ConsoleEventSink:
    """Print one compact, human-readable line per event."""

    def __init__(self, *, out: Callable[[str], None] | None = None) -> None:
        self._out = out or print

    def emit(self, event: AgentEvent) -> None:
        payload = event.payload
        if event.event_type is EventType.STEP_STARTED:
            self._out(
                f"[run {event.run_id[:8]}] step {payload.get('step')} started"
            )
        elif event.event_type is EventType.TOOL_CALLED:
            self._out(
                f"[run {event.run_id[:8]}] -> {payload.get('name')} "
                f"{payload.get('args') or ''}".rstrip()
            )
        elif event.event_type is EventType.TOOL_COMPLETED:
            self._out(
                f"[run {event.run_id[:8]}]    {payload.get('status')}: "
                f"{payload.get('name')}"
            )
        else:
            self._out(
                f"[run {event.run_id[:8]}] {event.event_type.value} "
                f"#{event.sequence}"
            )


class MemoryEventSink:
    """Accumulate events in a list; the default sink for tests."""

    def __init__(self) -> None:
        self.events: list[AgentEvent] = []

    def emit(self, event: AgentEvent) -> None:
        self.events.append(event)

    @property
    def sequences(self) -> list[int]:
        """The ``sequence`` values, in emission order."""
        return [event.sequence for event in self.events]

    def by_type(self, event_type: EventType) -> list[AgentEvent]:
        return [e for e in self.events if e.event_type is event_type]
