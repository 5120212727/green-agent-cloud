"""Message budget and compaction tests."""

from __future__ import annotations

import pytest

from agent.context import SUMMARY_PREFIX, compact_messages, message_size


def test_under_budget_is_copied() -> None:
    source = [
        {"role": "system", "content": "rules"},
        {"role": "user", "content": "x"},
    ]
    result = compact_messages(source, max_chars=100)
    assert result == source
    assert result is not source


def test_system_and_recent_messages_are_retained() -> None:
    messages = [
        {"role": "system", "content": "security rules"},
        {"role": "user", "content": "old task " + "x" * 40},
        {"role": "assistant", "content": "old answer " + "x" * 40},
        {"role": "user", "content": "current task"},
        {"role": "assistant", "content": "current answer"},
    ]
    result = compact_messages(messages, max_chars=100, keep_recent=2)
    assert result[0] == messages[0]
    assert result[1]["content"].startswith(SUMMARY_PREFIX)
    assert result[-2:] == messages[-2:]


def test_tool_call_and_result_are_kept_together() -> None:
    messages = [
        {"role": "system", "content": "rules"},
        {"role": "user", "content": "old " + "x" * 100},
        {
            "role": "assistant",
            "content": "",
            "tool_calls": [{"id": "call-1", "function": {"name": "read"}}],
        },
        {"role": "tool", "tool_call_id": "call-1", "content": "result"},
        {"role": "assistant", "content": "done"},
    ]
    result = compact_messages(messages, max_chars=160, keep_recent=1)
    ids = [message.get("tool_call_id") for message in result]
    assert "call-1" in ids
    assert any("call-1" in str(message.get("tool_calls")) for message in result)


def test_invalid_budget() -> None:
    with pytest.raises(ValueError):
        compact_messages([], max_chars=0)
    with pytest.raises(ValueError):
        compact_messages([], keep_recent=0)


def test_message_size_counts_metadata() -> None:
    plain = message_size({"role": "tool", "content": "x"})
    linked = message_size(
        {"role": "tool", "content": "x", "tool_call_id": "call-1"}
    )
    assert linked > plain
