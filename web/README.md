# Green Agent Web 控制台 · Phase6-04

工作概览和审批中心使用 `src/demo.ts` 中的只读样例。项目管理、任务列表、注册、登录、退出和会话校验使用真实 Go API。审批操作仍为只读。登录后可用 `/#projects`、`/#tasks`、`/#approvals` 访问对应页面。

在 `/#projects` 可新建、搜索、查看、编辑和删除当前账号拥有的项目。仓库地址可选，默认分支为 `main`。每次打开新建表单都会生成独立创建键。若保存结果未确认，保持内容不变并在同一表单重试。取消、刷新或离开后请先检查列表，再决定是否新建。删除需二次确认，有活动任务时服务端返回 409。返回列表后可手动刷新。项目请求绑定发起时的认证版本，切换账号后丢弃旧响应。

在项目详情点击「查看任务」，或从 `/#tasks` 选择所属项目。可搜索标题、描述、分支或任务 ID，按状态筛选并手动刷新。新建任务默认使用项目分支；标题留空时由服务端从描述生成。每次打开表单生成新幂等键，提交结果不确定时请在同一表单原样重试；离开表单后先检查任务列表。提交成功会创建 Task 和 Run。取消请求被接受不代表执行已停止，请刷新详情确认最终状态。

## 本地预览

先按照 [服务端说明](../server/README.md) 启动 PostgreSQL 和 Go API。仅验证认证、项目管理、任务提交及未领取任务取消时无需 Worker、RabbitMQ 或 Runtime。Vite 开发和预览服务器将 `/api/v1` 转发到 `http://127.0.0.1:8080`，可在启动前设置 `GREEN_API_ORIGIN` 覆盖。生产环境需配置同源反向代理。

浏览器将 Bearer Token 保存到同源 localStorage，刷新后先请求 `/auth/me`，验证成功后打开原页面。窗口重新聚焦以及每隔一分钟都会复查。网络中断时可重连；退出会同步清除同源标签页的登录状态。如果撤销请求失败，服务端会话可能仍有效至过期。

使用 Node.js 20.19+ 或 22.12+，在仓库根目录执行：

```sh
cd web
npm ci
npm run dev
```

打开终端输出的地址（通常为 http://localhost:5173）。点击概览状态卡可筛选任务，再次点击取消筛选。打开任务详情后可按 Escape 关闭。移动端使用左上角菜单切换页面。

## 构建与验证

`npm run build` 执行 TypeScript 严格检查并生成 `dist/`。`npm run preview` 可预览构建产物。

```sh
npx playwright install chromium
npm test
```

Windows 已安装 Edge 时也可直接在 PowerShell 运行：

```powershell
$env:BROWSER_CHANNEL = 'msedge'
npm.cmd test
```

Playwright 自动在 127.0.0.1:4178 启动临时开发服务器，请保持该端口空闲。测试使用桌面和手机宽度验证搜索、弹窗、审批入口、项目导航和后退导航。默认使用模拟会话，无需数据库。真实联调会创建账号、项目和待处理任务，请勿启动消费该测试库的 Worker，请仅指向隔离测试库对应的 API，在 web 目录执行：

```powershell
$env:GREEN_AUTH_E2E = "1"
$env:GREEN_API_ORIGIN = "http://127.0.0.1:18062"
npm.cmd test
```
