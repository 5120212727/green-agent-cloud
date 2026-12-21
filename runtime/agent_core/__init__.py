"""Agent Runtime core: domain model, event sinks, and the run loop adapter.

This package is the evolving home of the remote-schedulable Agent Runtime.
The legacy ``agent/`` package keeps working during the migration; new
abstractions land here first, then the old entry points switch over.
"""

from runtime.agent_core.domain import (
    AgentEvent,
    AgentRun,
    AgentStep,
    EventType,
    RunStatus,
    StepStatus,
    StepType,
    ToolCall,
    ToolCallResult,
    ToolStatus,
    new_id,
    utc_now,
)
from runtime.agent_core.sink import (
    ConsoleEventSink,
    EventSink,
    MemoryEventSink,
)

__all__ = [
    "AgentEvent",
    "AgentRun",
    "AgentStep",
    "ConsoleEventSink",
    "EventSink",
    "EventType",
    "MemoryEventSink",
    "RunStatus",
    "StepStatus",
    "StepType",
    "ToolCall",
    "ToolCallResult",
    "ToolStatus",
    "new_id",
    "utc_now",
]
