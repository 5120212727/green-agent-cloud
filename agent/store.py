"""SQLite persistence for sessions, messages, and task outcomes."""

from __future__ import annotations

import json
import sqlite3
import time
from pathlib import Path
from typing import Any

from agent.agent import Message


class SessionStore:
    """Small SQLite store with explicit JSON boundaries.

    The store is intentionally independent from the model provider and tool
    registry. It persists conversation state after each completed or failed
    task, so a new process can restore the last consistent history.
    """

    def __init__(self, path: str | Path) -> None:
        self.path = str(path)
        self._connection = sqlite3.connect(self.path)
        self._connection.row_factory = sqlite3.Row
        self._connection.execute("PRAGMA foreign_keys = ON")
        self._connection.executescript(
            """
            CREATE TABLE IF NOT EXISTS sessions (
                id TEXT PRIMARY KEY,
                workspace TEXT NOT NULL,
                created_at REAL NOT NULL,
                updated_at REAL NOT NULL
            );
            CREATE TABLE IF NOT EXISTS messages (
                session_id TEXT NOT NULL,
                sequence INTEGER NOT NULL,
                role TEXT NOT NULL,
                content TEXT NOT NULL,
                metadata TEXT NOT NULL,
                PRIMARY KEY (session_id, sequence),
                FOREIGN KEY (session_id) REFERENCES sessions(id)
                    ON DELETE CASCADE
            );
            CREATE TABLE IF NOT EXISTS outcomes (
                session_id TEXT NOT NULL,
                sequence INTEGER NOT NULL,
                text TEXT,
                error TEXT,
                steps INTEGER NOT NULL,
                tool_calls INTEGER NOT NULL,
                seconds REAL NOT NULL,
                created_at REAL NOT NULL,
                PRIMARY KEY (session_id, sequence),
                FOREIGN KEY (session_id) REFERENCES sessions(id)
                    ON DELETE CASCADE
            );
            """
        )
        self._connection.commit()

    def close(self) -> None:
        self._connection.close()

    def __enter__(self) -> SessionStore:
        return self

    def __exit__(self, *_args: object) -> None:
        self.close()

    def create(self, session_id: str, workspace: str) -> None:
        now = time.time()
        self._connection.execute(
            "INSERT OR IGNORE INTO sessions(id, workspace, created_at, "
            "updated_at) VALUES (?, ?, ?, ?)",
            (session_id, workspace, now, now),
        )
        self._connection.commit()

    def save_state(
        self,
        session_id: str,
        messages: list[Message],
        outcome: Any,
    ) -> None:
        self.create(session_id, "")
        now = time.time()
        with self._connection:
            self._connection.execute(
                "DELETE FROM messages WHERE session_id = ?", (session_id,)
            )
            self._connection.executemany(
                "INSERT INTO messages(session_id, sequence, role, content, "
                "metadata) VALUES (?, ?, ?, ?, ?)",
                [
                    (
                        session_id,
                        index,
                        str(message.get("role", "")),
                        self._content(message.get("content")),
                        json.dumps(
                            {
                                key: value
                                for key, value in message.items()
                                if key not in {"role", "content"}
                            },
                            ensure_ascii=False,
                            default=str,
                        ),
                    )
                    for index, message in enumerate(messages)
                ],
            )
            next_sequence = self._next_outcome_sequence(session_id)
            self._connection.execute(
                "INSERT INTO outcomes(session_id, sequence, text, error, "
                "steps, tool_calls, seconds, created_at) "
                "VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
                (
                    session_id,
                    next_sequence,
                    outcome.text,
                    outcome.error,
                    outcome.steps,
                    outcome.tool_calls,
                    outcome.seconds,
                    now,
                ),
            )
            self._connection.execute(
                "UPDATE sessions SET updated_at = ? WHERE id = ?",
                (now, session_id),
            )

    def load_messages(self, session_id: str) -> list[Message] | None:
        rows = self._connection.execute(
            "SELECT role, content, metadata FROM messages WHERE session_id = ? "
            "ORDER BY sequence",
            (session_id,),
        ).fetchall()
        if not rows:
            return None
        messages: list[Message] = []
        for row in rows:
            message: Message = {
                "role": row["role"],
                "content": row["content"],
            }
            metadata = json.loads(row["metadata"])
            if isinstance(metadata, dict):
                message.update(metadata)
            messages.append(message)
        return messages

    def list_sessions(self) -> list[dict[str, Any]]:
        rows = self._connection.execute(
            "SELECT id, workspace, created_at, updated_at FROM sessions "
            "ORDER BY updated_at DESC"
        ).fetchall()
        return [dict(row) for row in rows]

    def _next_outcome_sequence(self, session_id: str) -> int:
        row = self._connection.execute(
            "SELECT COALESCE(MAX(sequence), -1) + 1 AS next_sequence "
            "FROM outcomes WHERE session_id = ?",
            (session_id,),
        ).fetchone()
        return int(row["next_sequence"])

    @staticmethod
    def _content(value: object) -> str:
        if isinstance(value, str):
            return value
        return json.dumps(value, ensure_ascii=False, default=str)
