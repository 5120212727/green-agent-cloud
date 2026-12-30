# Green Agent Cloud — Go API 控制面

Go Gin API 负责用户、项目、任务、运行记录和事件账本，独立 Go Worker 消费 RabbitMQ 消息，通过 gRPC 调用 Python Agent Runtime。

## 当前能力

- `POST /api/v1/auth/register` 注册用户
- `POST /api/v1/auth/login` 登录并取得 Bearer Token
- `GET /api/v1/auth/me` 使用 Bearer Token 查询当前用户（id、username、email）和 UTC 有效期 `expires_at`；缺失、过期或已撤销的凭据返回 401。
- `POST /api/v1/auth/logout` 使当前 Token 失效
- 项目增删改查，所有项目按 owner 隔离。名称、仓库地址或默认分支含 NUL 时，创建和修改均返回 400。
- `POST /api/v1/projects` 可传 `idempotency_key`（非空白，最多 128 字符）。同一用户同键首次创建返回 201，按原始内容重试返回 200 和原项目当前状态，改动内容返回 409，原项目已删除返回 404。比较前去除字段首尾空白，仓库默认为空，分支默认为 `main`。不传键的请求独立创建。
- `POST /api/v1/projects/{project_id}/tasks` 创建任务和 Run
- `GET /api/v1/projects/{project_id}/tasks`、`GET /api/v1/tasks/{task_id}` 查询任务
- `GET /api/v1/tasks/{task_id}/runs` 查询运行记录
- `GET /api/v1/runs/{run_id}` 查询状态、尝试次数与租约
- `GET /api/v1/runs/{run_id}/steps` 查询步骤和起止时间
- `GET /api/v1/runs/{run_id}/events?after=N&limit=100` 按序号重放事件。`limit` 范围 1–500，默认 100；`has_more` 为真时将 `next_after` 作为下一页的 `after`。
- `POST /api/v1/runs/{run_id}/cancel` 取消运行
- 相同项目中的 `idempotency_key` 重复提交时，若提示词、标题、模型、最大步数和分支（应用默认值后）一致，返回原 Task 和 Run；否则返回 HTTP 409。
- Runtime 事件逐条到达后，和 Run 状态在同一个数据库事务中写入

## 启动

需要 PostgreSQL、RabbitMQ 和 Python Runtime。升级前先排空旧版本正在运行的任务；历史运行不会被自动重新投递。API、Worker 和 Runtime 使用相同的工作区绝对路径，API 与 Worker 指向同一 Runtime。

```powershell
$env:DATABASE_URL = "postgres://green:green@localhost:5432/green_agent?sslmode=disable"
$env:RABBITMQ_URL = "amqp://guest:guest@localhost:5672/"
$env:RUNTIME_ADDR = "localhost:50051"
$env:HTTP_ADDR = "127.0.0.1:8080"
$env:WORKSPACE_ROOT = "./workspaces"

# 分别在三个终端启动，Go 命令从 server 目录执行，沿用上面的环境变量
python -m runtime.server  # 在仓库根目录执行
go run ./cmd/api
go run ./cmd/worker
```

API 启动时执行 `server/internal/db/migrations/*.sql`。迁移版本记录在 `schema_migrations`，首次升级会保留原有 Task、Run 和 Event。没有项目归属的旧任务不会被自动分配给新用户。

## 调度和恢复

1. API 在同一事务创建 Task、Run 和 `run_outbox`，即使消息代理暂时离线也可以提交任务。Worker 通过 `SKIP LOCKED` 扫描到期记录，收到 RabbitMQ 发布确认后才删除记录。持久队列 `green.runs` 只携带 Run ID。
2. 每个 Worker 一次消费一条，执行结束再确认。PostgreSQL 条件更新负责领取和续租，租期 60 秒，每 20 秒续租。每次事件写入检查归属和有效期，Step、Event 和状态一同提交。重复消息不会再次领取已占用或已结束的 Run。
3. 每 5 秒扫描过期租约。尚未记录工具调用时，超时、临时网络故障和 Runtime 标记为可重试的错误分别在 2、10、30 秒后重新调度。每次尝试使用新的 Run ID 和工作区，`attempt_count` 从 1 开始。使用任务的 `/runs` 接口查看全部尝试。取消不重试；不可重试的失败和耗尽重试的任务将最终 Run ID 投递到 `green.runs.dead`。
4. 这是至少一次投递和按 Run 重启，不是从中间步骤恢复。外部副作用需要工具自身保证幂等。队列和数据库应按部署隔离，多个 Worker 可以共享同一套服务。

## 取消与故障处理

升级时先停旧 Worker，部署支持 `ExecuteGuarded` 和 `tool-ack=v1` 的 Python Runtime，运行数据库迁移 `004_task_cancel.sql` 并更新 API，再启动新 Worker。API 与 Worker 需要连接同一个 Runtime 实例，运行中的取消标记保存在该实例内存中。

- 取消意图保存在 Task 上。恢复事务在创建重试前锁定 Task，取消请求也在该锁内定位当前尝试。对于已领取的任务，Runtime 注册后等待 Worker 复核租约和取消标记才启动。已经进入执行的工具仍按协作式取消处理，不能撤销已发生的副作用。
- Outbox 发布与消费分别持有 RabbitMQ 连接，任一连接失败后独立等待 2 秒重连。发布超时不会取消正在执行的任务。
- 对 `40001` 和 `40P01`，Worker 分别等待 25、50 毫秒后重试同一事件事务，最多共 3 次。`control.failed` 中的 `retryable` 表示错误是否为瞬态，`attempt` 表示 Run 尝试次数。事件写入重试耗尽后不自动重跑 Agent。详细错误仅写入服务日志。

- `accepted=true` 代表取消意图已持久化，最终结果以 Run 终态为准。Worker 每秒检查一次取消意图，通知失败会再次尝试。工具已在执行时继续接收其结果；若 Runtime 已完成，保留 `run.completed` 和原始结果。
- 启动及每次工具准入均复核租约与取消标记，明确回滚的瞬态数据库错误按上述退避规则重试。Runtime 等待每条确认最多 8 秒。Worker 提交 `tool.called` 后才允许该工具执行。
- 一旦记录 `tool.called`，后续失败或租约过期均不再自动重跑，即使工具已有结果。控制面无法确认执行结果时，Run 标记 `failed`，事件包含 `EXECUTION_UNCERTAIN` 并进入死信队列。即使用户已经申请取消，也会保留该失败事件和死信，`cancel_requested=true` 仅作为审计记录。人工核对调用记录、外部系统和工作区后再决定是否重新提交任务。没有跨 Run 的工具幂等保证。
- 模型及 Runtime 失败事件只公开预定义分类和重试标记；可通过 Run ID、事件 ID 关联内部日志。

## 任务请求

```json
{
  "title": "修复登录并发问题",
  "prompt": "修复登录接口的并发问题，并补充单元测试。",
  "branch": "agent/fix-login-race",
  "model": "",
  "max_steps": 30,
  "idempotency_key": "login-race-001"
}
```

工作区由服务端根据 `WORKSPACE_ROOT/user/project/run` 生成。客户端不能直接提交主机路径。

## 测试

```powershell
# Go 编译、单元测试和 vet
go test ./...
go vet ./...

# 需要临时 PostgreSQL 时运行集成测试
$env:TEST_DATABASE_URL = "postgres://postgres:password@127.0.0.1:5432/green_test?sslmode=disable"
# 请使用独立测试库和独立 RabbitMQ 测试环境
$env:TEST_RABBITMQ_URL = "amqp://guest:guest@localhost:5672/"
go test ./internal/db ./internal/api -run 'Test(MigrateFromLegacySchema|PhaseTwoFlow|PhaseThree)' -v -count=1
```

## Phase5-05：Runtime 人工审批

先停止旧 Worker，部署支持 `approval-bridge=v1` 的 Python Runtime，再启动新 Worker。旧 Runtime 缺少能力时，新 Worker 会在执行确认前中止。新 Worker 在 `ExecuteGuarded` 首帧开启 `interactive_approval`；缺少该选项的 ExecuteGuarded 调用在模型初始化前被拒绝。本地 CLI 沿用原权限策略。

单 Agent 和多 Agent 的 Executor 遇到 `needs_approval(args)` 为真的工具时都会暂停，包括可自动信任的写入。Run 和 Task 保持 `running`，以 `pending` 审批记录表示等待。通过事件查询或 SSE 获取 `approval.required` 的 `approval_id`、工具名、调用 ID 和风险级别；Step 关联在事件外层。原始参数通过独立的 gRPC 字段写入 `approval_requests.arguments`，不复制到审批事件或受审批的 `tool.called`。

- `POST /api/v1/approvals/{approval_id}/approve`：批准当前调用，Runtime 仍须等待 Worker 持久化 `tool.called` 并确认后才执行。
- `POST /api/v1/approvals/{approval_id}/reject`：跳过该工具，向模型返回 `denied` 结果，允许模型继续。人工决策只由 Go 记录一次。

等待期间 Worker 每 200 毫秒查询一次审批，继续续租，计入原有 30 分钟 Run 总时限。取消或失去租约不会授权工具。断流后原执行无法原地恢复，终态和过期租约由现有清理机制关闭未决审批。每个 Run 的工具调用 ID 必须唯一。
