"""Deterministic message-budgeting and history compaction helpers."""

from __future__ import annotations

from collections.abc import Sequence

from agent.agent import Message

DEFAULT_MAX_CHARS = 120_000
SUMMARY_PREFIX = "[Earlier conversation compacted]"


def message_size(message: Message) -> int:
    content = message.get("content")
    size = len(content) if isinstance(content, str) else len(str(content or ""))
    if message.get("tool_calls"):
        size += len(str(message["tool_calls"]))
    if message.get("tool_call_id"):
        size += len(str(message["tool_call_id"]))
    return size


def _tool_call_ids(message: Message) -> set[str]:
    calls = message.get("tool_calls")
    if not isinstance(calls, list):
        return set()
    return {
        str(call.get("id"))
        for call in calls
        if isinstance(call, dict) and call.get("id")
    }


def _complete_groups(messages: Sequence[Message]) -> list[list[Message]]:
    """Group assistant tool calls with their results and final reply."""
    groups: list[list[Message]] = []
    current: list[Message] = []
    pending: set[str] = set()
    waiting_for_reply = False
    for message in messages:
        role = message.get("role")
        if not current and role == "assistant" and not _tool_call_ids(message):
            groups.append([message])
            continue
        current.append(message)
        if role == "assistant":
            pending.update(_tool_call_ids(message))
            if waiting_for_reply:
                groups.append(current)
                current = []
                waiting_for_reply = False
        elif role == "tool":
            call_id = message.get("tool_call_id")
            if call_id is not None:
                pending.discard(str(call_id))
            if not pending:
                waiting_for_reply = True
        elif role == "user" and len(current) == 1:
            groups.append(current)
            current = []
    if current:
        groups.append(current)
    return groups


def compact_messages(
    messages: Sequence[Message],
    *,
    max_chars: int = DEFAULT_MAX_CHARS,
    keep_recent: int = 8,
) -> list[Message]:
    """Compact old history while preserving safe message relationships.

    System instructions are always retained. The newest complete message
    groups are retained until the budget is met. Older content becomes a
    summary marker instead of being silently dropped.
    """
    if max_chars <= 0:
        raise ValueError("max_chars must be positive")
    if keep_recent < 1:
        raise ValueError("keep_recent must be positive")
    source = [dict(message) for message in messages]
    if sum(message_size(message) for message in source) <= max_chars:
        return source

    system = [message for message in source if message.get("role") == "system"]
    non_system = [
        message for message in source if message.get("role") != "system"
    ]
    groups = _complete_groups(non_system)
    recent_groups: list[list[Message]] = []
    recent_count = 0
    for group in reversed(groups):
        if recent_groups and recent_count >= keep_recent:
            break
        recent_groups.insert(0, group)
        recent_count += len(group)
    recent = [message for group in recent_groups for message in group]
    recent_ids = {id(message) for message in recent}
    older = [message for message in non_system if id(message) not in recent_ids]
    summary = {
        "role": "system",
        "content": (
            f"{SUMMARY_PREFIX}: {len(older)} earlier messages omitted. "
            "Use the retained tool results and current task as source of truth."
        ),
    }
    compacted = [*system, summary, *recent]
    return compacted
