"""SQLite session persistence tests."""

from __future__ import annotations

from pathlib import Path

from agent.store import SessionStore


class TestSessionStore:
    def test_round_trip_messages_and_outcome(self, tmp_path: Path) -> None:
        path = tmp_path / "sessions.db"
        with SessionStore(path) as store:
            store.create("s1", "/project")
            messages = [
                {"role": "system", "content": "rules"},
                {
                    "role": "tool",
                    "tool_call_id": "call-1",
                    "content": "result",
                },
            ]
            outcome = type(
                "OutcomeLike",
                (),
                {
                    "text": "done",
                    "error": None,
                    "steps": 2,
                    "tool_calls": 1,
                    "seconds": 0.5,
                },
            )()
            store.save_state("s1", messages, outcome)
            assert store.load_messages("s1") == messages
            listed = store.list_sessions()
            assert listed[0]["id"] == "s1"
            assert listed[0]["workspace"] == "/project"

        with SessionStore(path) as reopened:
            assert reopened.load_messages("s1") == messages

    def test_missing_session_has_no_messages(self, tmp_path: Path) -> None:
        with SessionStore(tmp_path / "sessions.db") as store:
            assert store.load_messages("missing") is None
