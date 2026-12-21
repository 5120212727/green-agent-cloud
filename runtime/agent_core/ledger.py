"""Event ledger: assign sequences, fan out to sinks, and track checkpoints.

The ledger owns the ``sequence`` counter for a run. Every event emitted by
the loop goes through :meth:`EventLedger.emit`, which:

- stamps a monotonically increasing ``sequence`` scoped to the run,
- fans the event out to every registered :class:`EventSink`,
- records checkpoints (a step boundary the run can resume from).

This is the in-memory stand-in for the persisted event ledger described in
the design doc; a database-backed version will keep the same interface so
the control plane can replay events and resume crashed runs.
"""

from __future__ import annotations

from collections.abc import Iterable
from typing import Any

from runtime.agent_core.domain import AgentEvent, EventType, utc_now
from runtime.agent_core.sink import EventSink


class EventLedger:
    """Sequences events and broadcasts them to sinks."""

    def __init__(self, run_id: str, *, sinks: Iterable[EventSink] = ()) -> None:
        self.run_id = run_id
        self.sinks = list(sinks)
        self._sequence = 0
        self.checkpoints: list[AgentEvent] = []

    @property
    def sequence(self) -> int:
        """The last assigned sequence number."""
        return self._sequence

    def add_sink(self, sink: EventSink) -> None:
        self.sinks.append(sink)

    def emit(
        self,
        event_type: EventType,
        payload: dict[str, Any] | None = None,
        *,
        step_id: str | None = None,
    ) -> AgentEvent:
        """Create, sequence, and broadcast an event; returns it."""
        self._sequence += 1
        event = AgentEvent(
            run_id=self.run_id,
            sequence=self._sequence,
            event_type=event_type,
            step_id=step_id,
            payload=payload or {},
        )
        for sink in self.sinks:
            sink.emit(event)
        return event

    def checkpoint(
        self, step_id: str, payload: dict[str, Any] | None = None
    ) -> AgentEvent:
        """Record a resumable step boundary."""
        event = self.emit(
            EventType.CHECKPOINT_CREATED,
            payload or {},
            step_id=step_id,
        )
        self.checkpoints.append(event)
        return event


def new_ledger(run_id: str, *, sinks: Iterable[EventSink] = ()) -> EventLedger:
    """Convenience constructor that also emits ``run.created``."""
    ledger = EventLedger(run_id, sinks=sinks)
    ledger.emit(EventType.RUN_CREATED, {"created_at": utc_now()})
    return ledger
