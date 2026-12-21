from __future__ import annotations

import json
from pathlib import Path

from agent.memory import MemoryStore


def test_memory_survives_new_store_instance(tmp_path: Path) -> None:
    path = tmp_path / "memory.json"
    MemoryStore(path).remember(
        "name", "乐悠", category="addressing", confidence=0.98
    )

    reopened = MemoryStore(path)
    assert reopened.all() == {"name": "乐悠"}
    assert reopened.records()[0]["category"] == "addressing"
    assert reopened.records()[0]["confidence"] == 0.98
    assert "name: 乐悠" in reopened.prompt_text()


def test_legacy_flat_memory_is_readable(tmp_path: Path) -> None:
    path = tmp_path / "memory.json"
    path.write_text('{"name": "乐悠"}\n', encoding="utf-8")

    store = MemoryStore(path)
    assert store.all() == {"name": "乐悠"}
    assert store.records()[0]["category"] == "legacy"


def test_forget_and_clear_remove_persisted_data(tmp_path: Path) -> None:
    path = tmp_path / "memory.json"
    store = MemoryStore(path)
    store.remember("name", "乐悠")
    store.remember("language", "简体中文")

    assert store.forget("name") is True
    assert MemoryStore(path).all() == {"language": "简体中文"}
    store.clear()
    assert json.loads(path.read_text(encoding="utf-8")) == {
        "version": 2,
        "memories": [],
    }


def test_memory_rejects_empty_or_oversized_values(tmp_path: Path) -> None:
    store = MemoryStore(tmp_path / "memory.json")
    for key, value in (("", "value"), ("key", ""), ("key", "x" * 2001)):
        try:
            store.remember(key, value)
        except ValueError:
            pass
        else:
            raise AssertionError("invalid memory should be rejected")
