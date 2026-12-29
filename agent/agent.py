"""Agent loop: model response -> tool calls -> tool results -> repeat.

    user task
       |
    model response
       |
    tool calls? -- no --> final answer
       | yes
    approve + execute local tools
       |
    append tool results, ask the model again

Events emitted through `on_event` (dicts with a "type" key):

- step:      step, max_steps, model
- assistant: text
- tool:      name, args, args_text
- result:    name, args, status ("ok" | "error" | "denied"), preview
"""

from __future__ import annotations

import json
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import TYPE_CHECKING, Any, NoReturn, Protocol

from agent.llm import ModelCancelled, Provider, is_retryable, status_of
from agent.tools import Args, Tool, definitions

if TYPE_CHECKING:
    from runtime.agent_core.sink import EventSink

INSTRUCTIONS_FILE = Path(__file__).with_name("instructions.md")
INSTRUCTIONS = INSTRUCTIONS_FILE.read_text(encoding="utf-8").strip()
DEFAULT_MAX_STEPS = 30
MAX_RESULT_CHARS = 60_000
LOG_RESULT_CHARS = 4_000
EMPTY_REPLY = "(Agent finished without a text response.)"

Message = dict[str, Any]
Event = dict[str, Any]
OnEvent = Callable[[Event], None]


class Approver(Protocol):
    def approve(self, tool: Tool, args: Args) -> bool: ...


class ModelProvider(Protocol):
    """What the loop needs from an LLM client (see agent.llm.Provider)."""

    model: str

    def respond(
        self,
        messages: Sequence[Message],
        tools: Sequence[dict[str, Any]] | None = None,
    ) -> Any: ...


class AgentError(Exception):
    """The loop stopped abnormally; `messages` holds the history so far."""

    def __init__(self, message: str, messages: list[Message]) -> None:
        super().__init__(message)
        self.messages = messages


@dataclass
class AgentResult:
    text: str
    messages: list[Message]


def error_text(error: object) -> str:
    if isinstance(error, BaseException):
        return str(error) or type(error).__name__
    if error is None:
        return ""
    return str(error)


def render_tool_result(value: object, max_chars: int = MAX_RESULT_CHARS) -> str:
    if isinstance(value, str):
        serialized = value
    else:
        serialized = json.dumps(
            value, indent=2, ensure_ascii=False, default=str
        )
    if len(serialized) <= max_chars:
        return serialized
    return f"{serialized[:max_chars]}\n...[tool result truncated by harness]"


def _part_text(part: object) -> str:
    if isinstance(part, str):
        return part
    if isinstance(part, dict):
        return str(part.get("text") or "")
    return str(getattr(part, "text", None) or "")


def _field(obj: object, name: str) -> Any:
    if isinstance(obj, dict):
        return obj.get(name)
    return getattr(obj, name, None)


def message_text(message: object) -> str:
    content = _field(message, "content")
    if isinstance(content, str):
        return content
    if isinstance(content, (list, tuple)):
        return "".join(_part_text(part) for part in content)
    return ""


def result_status(rendered: str) -> str:
    if rendered.startswith("ERROR:"):
        return "error"
    if rendered.startswith("DENIED:"):
        return "denied"
    return "ok"


def parse_tool_args(args_text: object) -> Args | None:
    """Parse the model's JSON arguments; None when unusable."""
    if isinstance(args_text, dict):
        return args_text
    if args_text is None:
        return {}
    if not isinstance(args_text, str):
        return None
    if not args_text.strip():
        return {}
    try:
        parsed = json.loads(args_text)
    except ValueError:
        return None
    return parsed if isinstance(parsed, dict) else None


def message_to_dict(message: object) -> Message:
    """Convert an SDK message (pydantic) to a plain dict for the history."""
    if isinstance(message, dict):
        result = dict(message)
    else:
        dump = getattr(message, "model_dump", None)
        if not callable(dump):
            raise TypeError(f"Unsupported message object: {type(message)!r}")
        result = dump(exclude_none=True)
    result.setdefault("role", "assistant")
    if not result.get("tool_calls"):
        result.setdefault("content", "")
    return result


@dataclass(frozen=True)
class ToolContext:
    registry: dict[str, Tool]
    permissions: Approver
    emit: Callable[[str, dict[str, Any]], None]
    stop: Callable[[], bool] | None = None
    approval_result: Callable[[], bool] | None = None


def run_tool_call(call: object, context: ToolContext) -> Message:
    function = _field(call, "function")
    name = _field(function, "name")
    args_text = _field(function, "arguments")
    call_id = _field(call, "id")
    tool = context.registry.get(name) if isinstance(name, str) else None
    args = parse_tool_args(args_text)

    interactive = context.approval_result
    gated = (
        interactive is not None
        and tool is not None
        and args is not None
        and tool.needs_approval(args)
    )
    allowed = True
    if gated:
        assert interactive is not None
        context.emit(
            "approval",
            {
                "tool_name": name,
                "tool_call_id": call_id,
                "arguments": args,
                "risk_level": "high",
            },
        )
        allowed = interactive()
    if allowed:
        data = {"name": name, "call_id": call_id}
        if not gated:
            data.update(args=args, args_text=args_text)
        context.emit("tool", data)

    result: object
    try:
        if tool is None:
            raise ValueError(f"Unknown tool requested: {name}")
        if args is None:
            raise ValueError("Invalid tool arguments.")
        if allowed and (gated or context.permissions.approve(tool, args)):
            if context.stop and context.stop():
                result = "DENIED: Run cancelled."
            else:
                result = tool.execute(args)
        else:
            result = "DENIED: User did not approve this tool call."
    except Exception as error:  # tool failures go back to the model
        result = f"ERROR: {error_text(error)}"

    rendered = render_tool_result(result)
    context.emit(
        "result",
        {
            "name": name,
            "args": args,
            "status": result_status(rendered),
            **({"human_decision": True} if gated else {}),
            "preview": rendered[:LOG_RESULT_CHARS],
            "call_id": call_id,
        },
    )
    return {
        "role": "tool",
        "tool_call_id": call_id,
        "content": rendered,
    }


def initial_messages(
    task: str,
    instructions: str,
    prior_messages: Sequence[Message] | None,
) -> list[Message]:
    user: Message = {"role": "user", "content": task}
    if prior_messages:
        return [*prior_messages, user]
    return [{"role": "system", "content": instructions}, user]


def model_failure(error: Exception) -> dict[str, Any]:
    return {
        "error": "Model request failed",
        "error_code": "MODEL_REQUEST_FAILED",
        "error_type": type(error).__name__,
        "retryable": is_retryable(error)
        or isinstance(error, (TimeoutError, ConnectionError))
        or (status_of(error) is None and isinstance(error.__cause__, OSError)),
    }


def run_agent(
    task: str,
    *,
    provider: ModelProvider,
    registry: dict[str, Tool],
    permissions: Approver,
    max_steps: int = DEFAULT_MAX_STEPS,
    instructions: str = INSTRUCTIONS,
    on_event: OnEvent | None = None,
    prior_messages: Sequence[Message] | None = None,
    stop: Callable[[], bool] | None = None,
    run_id: str | None = None,
    sink: EventSink | None = None,
    approval_result: Callable[[], bool] | None = None,
) -> AgentResult:
    """Run the tool loop until the model answers without tool calls.

    `stop` is polled around model and tool calls; a true value stops the loop
    with AgentError("Stopped by user.") and a history that is consistent
    (every tool call so far has its result), so the chat can continue.

    When `sink` is provided the loop also emits structured
    :class:`runtime.agent_core.domain.AgentEvent` records (with a
    monotonically increasing ``sequence``) through an event ledger, so the
    same run can be observed by the remote control plane while the legacy
    ``on_event`` dict stream keeps driving the local frontends. ``run_id``
    is auto-generated when not supplied, so every structured event carries
    a real run id.
    """
    from runtime.agent_core.domain import EventType, new_id
    from runtime.agent_core.ledger import new_ledger

    ledger = None
    if sink is not None:
        ledger = new_ledger(run_id or new_id(), sinks=[sink])

    def emit(kind: str, data: dict[str, Any]) -> None:
        if on_event is not None:
            on_event({"type": kind, **data})
        if ledger is not None:
            _emit_structured(ledger, kind, {**data, "step_id": step_id})

    step_id: str | None = None
    messages = initial_messages(task, instructions, prior_messages)

    def check_stop(pending: Sequence[object] = ()) -> None:
        if stop is not None and stop():
            cancel(pending)

    def cancel(pending: Sequence[object] = ()) -> NoReturn:
        # An assistant tool batch needs a matching reply for every call.
        for call in pending:
            messages.append(
                {
                    "role": "tool",
                    "tool_call_id": _field(call, "id"),
                    "content": "DENIED: Run cancelled.",
                }
            )
        if ledger is not None:
            ledger.emit(EventType.RUN_CANCELLED)
        raise AgentError("Stopped by user.", messages)

    context = ToolContext(registry, permissions, emit, stop, approval_result)
    tools = definitions(registry)

    if ledger is not None:
        ledger.emit(EventType.RUN_STARTED, {"task": task})

    for step in range(1, max_steps + 1):
        check_stop()
        model = provider.model
        step_id = new_id()
        emit(
            "step",
            {
                "step": step,
                "max_steps": max_steps,
                "model": model,
                "step_id": step_id,
            },
        )

        check_stop()  # Sending step.started may have blocked.
        try:
            if isinstance(provider, Provider) and stop is not None:
                response = provider.respond(messages, tools, stop=stop)
            else:
                response = provider.respond(messages, tools)
        except ModelCancelled:
            cancel()
        except Exception as error:  # model/network failure surfaces as an event
            check_stop()
            if ledger is not None:
                ledger.emit(
                    EventType.RUN_FAILED,
                    model_failure(error),
                )
            raise

        check_stop()
        choices = _field(response, "choices") or []
        message = _field(choices[0], "message") if choices else None
        if message is None:
            if ledger is not None:
                ledger.emit(EventType.RUN_FAILED, {"error": "no message"})
            raise AgentError("Model returned no message.", messages)

        messages.append(message_to_dict(message))

        text = message_text(message)
        calls = _field(message, "tool_calls") or []
        if not calls:
            check_stop()
            final_text = text or EMPTY_REPLY
            emit("assistant", {"text": final_text})
            if ledger is not None:
                ledger.emit(
                    EventType.STEP_COMPLETED,
                    {"step": step, "step_id": step_id},
                    step_id=step_id,
                )
                check_stop()
                ledger.emit(EventType.RUN_COMPLETED, {"text": final_text})
            return AgentResult(text=final_text, messages=messages)
        if text:
            emit("assistant", {"text": text})

        for index, call in enumerate(calls):
            check_stop(calls[index:])
            messages.append(run_tool_call(call, context))
        check_stop()

        if ledger is not None:
            ledger.emit(
                EventType.STEP_COMPLETED,
                {"step": step, "step_id": step_id},
                step_id=step_id,
            )
            ledger.checkpoint(
                step_id,
                {
                    "step": step,
                    "message_count": len(messages),
                },
            )

    if ledger is not None:
        ledger.emit(EventType.RUN_FAILED, {"error": "max steps exceeded"})
    raise AgentError(
        f"Agent exceeded the maximum of {max_steps} steps.", messages
    )


def _emit_structured(ledger: object, kind: str, data: dict[str, Any]) -> None:
    """Map a legacy event kind to a structured event on the ledger.

    Kept separate from the loop so the mapping stays in one place; the
    ledger's ``emit`` assigns the run-scoped sequence. Structured events
    carry ``call_id``/``step_id`` from the legacy data where present, so a
    ``tool.completed`` can be paired with its ``tool.called``.
    """
    from runtime.agent_core.domain import EventType, ToolStatus

    ledger_emit = ledger.emit  # type: ignore[attr-defined]
    if kind == "step":
        ledger_emit(
            EventType.STEP_STARTED,
            {
                "step": data.get("step"),
                "max_steps": data.get("max_steps"),
                "model": data.get("model"),
            },
            step_id=data.get("step_id"),
        )
    elif kind == "assistant":
        # A plain assistant reply is not a plan; the real Planner Agent will
        # emit ``plan.created`` itself in a later phase.
        ledger_emit(EventType.ASSISTANT_MESSAGE, {"text": data.get("text")})
    elif kind == "approval":
        ledger_emit(
            EventType.APPROVAL_REQUIRED, data, step_id=data.get("step_id")
        )
    elif kind == "tool":
        ledger_emit(
            EventType.TOOL_CALLED,
            {
                "call_id": data.get("call_id"),
                "name": data.get("name"),
                "args": data.get("args"),
                "args_text": data.get("args_text"),
            },
            step_id=data.get("step_id"),
        )
    elif kind == "result":
        status = data.get("status")
        ledger_emit(
            EventType.TOOL_COMPLETED,
            {
                "call_id": data.get("call_id"),
                "name": data.get("name"),
                "status": status,
                # Only the model receives the raw result of a gated tool.
                # Workflow evidence is derived from this public preview.
                "preview": "Tool result withheld"
                if data.get("human_decision")
                else data.get("preview"),
            },
            step_id=data.get("step_id"),
        )
        if status == ToolStatus.DENIED.value and not data.get("human_decision"):
            ledger_emit(
                EventType.APPROVAL_REJECTED,
                {"call_id": data.get("call_id"), "name": data.get("name")},
                step_id=data.get("step_id"),
            )
