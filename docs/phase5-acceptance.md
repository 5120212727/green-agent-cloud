# Phase5-06 真实联合验收（开发侧）

业务基线 `e5c7bed`，分支 `feat/phase5-sse-approval`。本轮新增独立验收程序，不改变服务行为。

## 复跑

使用一次性空 PostgreSQL 数据库和专用 RabbitMQ vhost，不要与其他 Worker 共享。需要 Go、项目 Python 开发依赖、可用的本机回环端口。仓库根目录执行：

```powershell
$env:DATABASE_URL='postgres://USER:PASSWORD@localhost:5432/phase5_test?sslmode=disable'
$env:RABBITMQ_URL='amqp://USER:PASSWORD@localhost:5672/phase5_test'
$env:PHASE5_ISOLATED='1'
python -m tests.phase5_live
```

程序构建并启动 Go API 和 Worker，独立启动 Python gRPC Runtime，用固定模型响应驱动真实 write 工具。HTTP 请求经过鉴权、任务创建、Outbox 和队列消费。程序终止自己的子进程并清理临时工作区；数据库及消息保留供核查。该脚本须显式执行，不属于普通 pytest。生产模型输出和完整 30 分钟超时不在本轮范围。

## 本地实测记录

| 模式及操作 | Run ID 前缀 | 终态 | 事件数 | 生成的文件编号 |
|---|---|---|---:|---|
| 单 Agent 批准 | 03ea0431 | completed | 13 | 1 |
| 单 Agent 拒绝 | 93f4e77d | completed | 12 | 无 |
| 首次审批取消 | 25847abf | cancelled | 5 | 无 |
| 等待时终止 Runtime | 7bfc380d | failed | 5 | 无 |
| 重启 Runtime 后由原 Worker 重试，在新审批处取消 | 5880ea0e | cancelled | 6 | 未单独检查 |
| 两步批准、拒绝 | 87cddeb0 | completed | 20 | 1 |
| 两步拒绝、批准 | f7550f4f | completed | 20 | 2 |
| 两步均批准 | 181d1b43 | completed | 21 | 1、2 |
| 首步已写入，第二步取消 | c1aa5d1c | failed | 14 | 1 |

8 个主场景逐项比对实时 SSE、Last-Event-ID 断点续传、after 续传和每页 3 条的 HTTP 事件查询；确认跨用户访问返回 404、重复提交返回原 Run、同向决策幂等、反向决策返回 409。逐条检查测试文件名和正文标记没有进入公开事件。不能据此保证模型主动复述的文本被过滤。

另用 SQL 核对末次运行的 9 个 Run，共 116 条事件，公开序号和非空来源序号均从 1 连续递增，全部释放租约，无 pending 审批。首次审批中断后旧请求返回 409，新 Run 重新请求审批。最后一例保留 approved、cancelled 两条审批记录，终态事件为 `control.failed / EXECUTION_UNCERTAIN`，禁止自动重试。RabbitMQ 最终快照：`green.runs` 就绪和未确认均为 0，`green.runs.dead` 就绪 1、未确认 0。同一隔离环境此前执行过一次调试，快照为该 vhost 总数，未按 Run ID 归因。

独立复审建议使用全新数据库及 vhost，另行核对死信 ID、真实工具调用次数和 Worker 崩溃后租约恢复。审批时间 UTC 格式和模型自主复述边界仍按 P3 跟踪。
