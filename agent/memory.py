"""Local persistence for explicit and classified cross-session memories."""

from __future__ import annotations

import contextlib
import json
import os
import tempfile
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

DEFAULT_MEMORY_PATH = Path.home() / ".green-agent" / "memory.json"
MAX_MEMORY_ITEMS = 100
MAX_KEY_CHARS = 80
MAX_VALUE_CHARS = 2_000


class MemoryStore:
    """Persist user-approved memories while reading the legacy flat format."""

    def __init__(self, path: Path | None = None) -> None:
        self.path = (path or DEFAULT_MEMORY_PATH).expanduser()

    def _read_payload(self) -> dict[str, Any]:
        try:
            payload = json.loads(self.path.read_text(encoding="utf-8"))
        except (FileNotFoundError, OSError, UnicodeError, json.JSONDecodeError):
            return {}
        return payload if isinstance(payload, dict) else {}

    def _read(self) -> dict[str, str]:
        payload = self._read_payload()
        if isinstance(payload.get("memories"), list):
            result: dict[str, str] = {}
            for item in payload["memories"]:
                if not isinstance(item, dict):
                    continue
                key = item.get("key")
                value = item.get("value")
                if isinstance(key, str) and isinstance(value, str):
                    result[key] = value
            return result
        return {
            key: value
            for key, value in payload.items()
            if isinstance(key, str) and isinstance(value, str)
        }

    def _read_records(self) -> list[dict[str, Any]]:
        payload = self._read_payload()
        if isinstance(payload.get("memories"), list):
            return [
                item for item in payload["memories"] if isinstance(item, dict)
            ]
        return [
            {
                "key": key,
                "value": value,
                "category": "legacy",
                "scope": "long_term",
                "confidence": 1.0,
            }
            for key, value in self._read().items()
        ]

    def _write(
        self,
        memories: dict[str, str],
        metadata: dict[str, dict[str, Any]] | None = None,
    ) -> None:
        self.path.parent.mkdir(parents=True, exist_ok=True)
        records = []
        for key, value in memories.items():
            info = (metadata or {}).get(key, {})
            records.append(
                {
                    "key": key,
                    "value": value,
                    "category": info.get("category", "general"),
                    "scope": info.get("scope", "long_term"),
                    "confidence": info.get("confidence", 1.0),
                    "updated_at": info.get(
                        "updated_at", datetime.now(UTC).isoformat()
                    ),
                }
            )
        payload = {"version": 2, "memories": records}
        fd, temporary = tempfile.mkstemp(
            prefix=f".{self.path.name}.", suffix=".tmp", dir=self.path.parent
        )
        try:
            with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as stream:
                json.dump(payload, stream, ensure_ascii=False, indent=2)
                stream.write("\n")
            os.replace(temporary, self.path)
        except BaseException:
            with contextlib.suppress(OSError):
                os.unlink(temporary)
            raise

    def all(self) -> dict[str, str]:
        return self._read()

    def records(self) -> list[dict[str, Any]]:
        return self._read_records()

    def remember(
        self,
        key: str,
        value: str,
        *,
        category: str = "general",
        scope: str = "long_term",
        confidence: float = 1.0,
    ) -> None:
        key = key.strip()
        value = value.strip()
        if not key or len(key) > MAX_KEY_CHARS:
            raise ValueError(
                f"Memory key must be 1-{MAX_KEY_CHARS} characters."
            )
        if not value or len(value) > MAX_VALUE_CHARS:
            raise ValueError(
                f"Memory value must be 1-{MAX_VALUE_CHARS} characters."
            )
        if not 0.0 <= confidence <= 1.0:
            raise ValueError("Memory confidence must be between 0 and 1.")
        memories = self._read()
        if key not in memories and len(memories) >= MAX_MEMORY_ITEMS:
            raise ValueError(
                f"Memory limit reached ({MAX_MEMORY_ITEMS} items)."
            )
        memories[key] = value
        metadata = {
            item["key"]: item
            for item in self._read_records()
            if isinstance(item.get("key"), str)
        }
        metadata[key] = {
            "category": category,
            "scope": scope,
            "confidence": confidence,
        }
        self._write(memories, metadata)

    def forget(self, key: str) -> bool:
        memories = self._read()
        if key not in memories:
            return False
        del memories[key]
        metadata = {
            item["key"]: item
            for item in self._read_records()
            if item.get("key") != key and isinstance(item.get("key"), str)
        }
        self._write(memories, metadata)
        return True

    def clear(self) -> None:
        if self.path.exists():
            self._write({})

    def prompt_text(self) -> str:
        memories = self._read()
        if not memories:
            return ""
        lines = [
            "User-approved long-term memories apply across sessions.",
            (
                "The 'name' key is the user's name; "
                "'assistant_name' is the assistant's name."
            ),
        ]
        lines.extend(f"- {key}: {value}" for key, value in memories.items())
        return "\n".join(lines)


__all__ = ["DEFAULT_MEMORY_PATH", "MemoryStore"]
