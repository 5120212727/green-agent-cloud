# Green Agent Cloud — Go API 控制面

Go 实现的 HTTP 控制面,通过 gRPC 调用 Python Agent Runtime,并用 PostgreSQL
持久化任务、运行记录与事件账本。这是「后端 + Agent 平台」的最小闭环。

## 架构

```text
HTTP 客户端
   │  POST /api/v1/tasks  GET /api/v1/runs/{id}  ...
   ▼
Gin API (server/)
   │  gRPC: AgentRuntime.ExecuteRun(stream RunEvent) / CancelRun
   ▼
Python Agent Runtime (runtime/)
   │  结构化事件流
   ▼
RunEvent -> PostgreSQL (JSONB payload)
```

## 目录结构

```text
server/
  cmd/api/main.go           入口:配置、DB、gRPC client、Gin 启动
  internal/
    config/config.go        环境变量配置(HTTP_ADDR/DATABASE_URL/RUNTIME_ADDR)
    db/db.go                PostgreSQL 连接 + GORM AutoMigrate
    model/model.go          Task / Run / RunEvent 领域模型
    runtime/client.go       gRPC client:ExecuteRun(stream) / CancelRun
    api/handlers.go         HTTP handlers 与路由
  gen/agentruntime/v1/      protoc 生成的 gRPC 代码(构建产物,由 proto 生成)
```

## 依赖

- Go 1.26+
- PostgreSQL(默认 `postgres://green:green@localhost:5432/green_agent`)
- 一个可连接的 Python Agent Runtime gRPC 服务(默认 `localhost:50051`)

## 运行

```bash
# 配置环境变量(可选,有默认值)
export DATABASE_URL="postgres://green:green@localhost:5432/green_agent?sslmode=disable"
export RUNTIME_ADDR="localhost:50051"
export HTTP_ADDR=":8080"

cd server
go run ./cmd/api
```

首次启动会通过 GORM AutoMigrate 自动建表(`tasks`、`runs`、`run_events`)。

## API

| 方法 | 路径 | 说明 |
|------|------|------|
| `POST` | `/api/v1/tasks` | 创建任务并启动一次运行,返回 `{task_id, run_id}` |
| `GET` | `/api/v1/runs/{id}` | 查询运行状态 |
| `GET` | `/api/v1/runs/{id}/events` | 查询历史事件(可选 `?after=sequence` 增量重放) |
| `POST` | `/api/v1/runs/{id}/cancel` | 取消运行 |

### 创建任务

```bash
curl -X POST http://localhost:8080/api/v1/tasks \
  -H 'Content-Type: application/json' \
  -d '{"workspace": "/path/to/project", "prompt": "run the tests", "model": "", "max_steps": 30}'
```

响应:

```json
{ "task_id": "…", "run_id": "…" }
```

任务与运行先落库,随后异步启动 Runtime 并消费事件流;HTTP 响应不等待运行结束。

### 查询事件(支持断点重放)

```bash
curl 'http://localhost:8080/api/v1/runs/{run_id}/events?after=0'
```

## 生成 gRPC 代码

`gen/` 下的代码由 `proto/agent_runtime.proto` 生成,不要手改。重新生成:

```bash
# 需先安装 protoc + protoc-gen-go + protoc-gen-go-grpc
protoc -I proto \
  --go_out=server --go_opt=module=github.com/5120212727/green-agent-cloud/server \
  --go-grpc_out=server --go-grpc_opt=module=github.com/5120212727/green-agent-cloud/server \
  proto/agent_runtime.proto
```

## 尚未实现(后续阶段)

- Python Runtime 的 gRPC server 端(当前只有契约与 Go client)
- 用户认证与登录
- RabbitMQ / Worker / Redis 租约
- SSE 实时推送、断线重放
- 多 Agent、RAG、MCP
