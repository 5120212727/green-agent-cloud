# Runtime 迁移说明

本文档记录从当前 `agent/` Demo 到 `runtime/` 远程可调度 Agent Runtime 的迁移策略。

## 迁移原则

1. **保持旧 CLI 可运行**：迁移期间 `agent/`、`cli.py`、`start.py`、`tui.py` 的行为不回归。
2. **先加新入口，再替换旧入口**：新抽象先落在 `runtime/`，旧入口逐步切换过去，不一次性重写。
3. **事件优先**：先保证每个工具调用都产生结构化事件，再谈实时推送与持久化。

## 目录映射

| 当前路径 | 后续位置 | 状态 |
|---|---|---|
| `agent/agent.py` | `runtime/agent_core/loop.py` | 待迁移（当前 `agent/agent.py` 已支持结构化事件输出） |
| `agent/llm.py` | `runtime/providers/openai_compatible.py` | 待迁移 |
| `agent/tools.py` | `runtime/agent_core/tool_registry.py` | 待迁移 |
| `agent/permissions.py` | `runtime/agent_core/policy.py` | 待迁移 |
| `agent/session.py` | `runtime/agent_core/session.py` | 待迁移 |
| `agent/context.py` | `runtime/agent_core/context.py` | 待迁移 |
| `tools/` | `runtime/tools/` | 待迁移 |
| `agent/eval.py` | `runtime/evals/runner.py` | 待迁移 |

## 阶段一已完成的抽象

- `runtime/agent_core/domain.py` — 领域对象：`AgentRun`、`AgentStep`、`AgentEvent`、`ToolCall`、`ToolCallResult`，均带 ID、时间戳与 `to_dict`/`from_dict` 往返。
- `runtime/agent_core/sink.py` — `EventSink` Protocol，含 `ConsoleEventSink`、`MemoryEventSink` 实现。
- `runtime/agent_core/ledger.py` — `EventLedger`，负责 run 作用域的 `sequence` 递增、事件扇出与 checkpoint 记录。
- `agent/agent.py` — `run_agent` 新增可选 `run_id`/`sink` 参数，在保留旧 `on_event` dict 流的同时发出结构化 `AgentEvent`。

## 下一步（阶段二起）

阶段一完成后进入 Go API 基础服务，暂不引入 PostgreSQL、RabbitMQ 与前端，避免基础抽象未稳定时产生返工。
