# Green Agent Cloud — Go API 控制面

Go Gin API 负责用户、项目、任务、运行记录和事件账本，并通过 gRPC 调用 Python Agent Runtime。

## 当前能力

- `POST /api/v1/auth/register` 注册用户
- `POST /api/v1/auth/login` 登录并取得 Bearer Token
- `POST /api/v1/auth/logout` 使当前 Token 失效
- 项目增删改查，所有项目按 owner 隔离
- `POST /api/v1/projects/{project_id}/tasks` 创建任务和 Run
- `GET /api/v1/projects/{project_id}/tasks`、`GET /api/v1/tasks/{task_id}` 查询任务
- `GET /api/v1/tasks/{task_id}/runs` 查询运行记录
- `GET /api/v1/runs/{run_id}` 查询状态
- `GET /api/v1/runs/{run_id}/events?after=N&limit=100` 按序号重放事件。`limit` 范围 1–500，默认 100；`has_more` 为真时将 `next_after` 作为下一页的 `after`。
- `POST /api/v1/runs/{run_id}/cancel` 取消运行
- 相同项目中的 `idempotency_key` 重复提交时，若提示词、标题、模型、最大步数和分支（应用默认值后）一致，返回原 Task 和 Run；否则返回 HTTP 409。
- Runtime 事件逐条到达后，和 Run 状态在同一个数据库事务中写入

## 启动

需要 PostgreSQL 和 Python Runtime gRPC 服务。

```powershell
$env:DATABASE_URL = "postgres://green:green@localhost:5432/green_agent?sslmode=disable"
$env:RUNTIME_ADDR = "localhost:50051"
$env:HTTP_ADDR = "127.0.0.1:8080"
$env:WORKSPACE_ROOT = "./workspaces"

python -m runtime.server
go run ./cmd/api
```

API 启动时执行 `server/internal/db/migrations/*.sql`。迁移版本记录在 `schema_migrations`，首次升级会保留原有 Task、Run 和 Event。没有项目归属的旧任务不会被自动分配给新用户。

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
go test ./internal/db ./internal/api -run 'Test(MigrateFromLegacySchema|PhaseTwoFlow)' -v
```
