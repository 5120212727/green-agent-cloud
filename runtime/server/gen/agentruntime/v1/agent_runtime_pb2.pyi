from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from typing import ClassVar as _ClassVar, Optional as _Optional

DESCRIPTOR: _descriptor.FileDescriptor

class RunRequest(_message.Message):
    __slots__ = ("run_id", "task_id", "workspace", "prompt", "model", "max_steps", "tool_event_id", "interactive_approval", "approval_event_id", "approval_decision")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    WORKSPACE_FIELD_NUMBER: _ClassVar[int]
    PROMPT_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    MAX_STEPS_FIELD_NUMBER: _ClassVar[int]
    TOOL_EVENT_ID_FIELD_NUMBER: _ClassVar[int]
    INTERACTIVE_APPROVAL_FIELD_NUMBER: _ClassVar[int]
    APPROVAL_EVENT_ID_FIELD_NUMBER: _ClassVar[int]
    APPROVAL_DECISION_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    task_id: str
    workspace: str
    prompt: str
    model: str
    max_steps: int
    tool_event_id: str
    interactive_approval: bool
    approval_event_id: str
    approval_decision: str
    def __init__(self, run_id: _Optional[str] = ..., task_id: _Optional[str] = ..., workspace: _Optional[str] = ..., prompt: _Optional[str] = ..., model: _Optional[str] = ..., max_steps: _Optional[int] = ..., tool_event_id: _Optional[str] = ..., interactive_approval: _Optional[bool] = ..., approval_event_id: _Optional[str] = ..., approval_decision: _Optional[str] = ...) -> None: ...

class RunEvent(_message.Message):
    __slots__ = ("event_id", "run_id", "sequence", "event_type", "step_id", "payload", "created_at", "approval_arguments")
    EVENT_ID_FIELD_NUMBER: _ClassVar[int]
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    SEQUENCE_FIELD_NUMBER: _ClassVar[int]
    EVENT_TYPE_FIELD_NUMBER: _ClassVar[int]
    STEP_ID_FIELD_NUMBER: _ClassVar[int]
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    CREATED_AT_FIELD_NUMBER: _ClassVar[int]
    APPROVAL_ARGUMENTS_FIELD_NUMBER: _ClassVar[int]
    event_id: str
    run_id: str
    sequence: int
    event_type: str
    step_id: str
    payload: bytes
    created_at: str
    approval_arguments: bytes
    def __init__(self, event_id: _Optional[str] = ..., run_id: _Optional[str] = ..., sequence: _Optional[int] = ..., event_type: _Optional[str] = ..., step_id: _Optional[str] = ..., payload: _Optional[bytes] = ..., created_at: _Optional[str] = ..., approval_arguments: _Optional[bytes] = ...) -> None: ...

class CancelRunRequest(_message.Message):
    __slots__ = ("run_id", "reason")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    reason: str
    def __init__(self, run_id: _Optional[str] = ..., reason: _Optional[str] = ...) -> None: ...

class CancelRunResponse(_message.Message):
    __slots__ = ("accepted",)
    ACCEPTED_FIELD_NUMBER: _ClassVar[int]
    accepted: bool
    def __init__(self, accepted: _Optional[bool] = ...) -> None: ...
