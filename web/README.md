# Green Agent Web 控制台 · Phase6-01

工作概览、项目管理、任务列表和审批中心使用 `src/demo.ts` 中的只读样例。页面不会访问 Go API，也不会实际批准工具调用。可直接用 `/#projects`、`/#tasks`、`/#approvals` 访问对应页面。

## 本地预览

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

Playwright 自动在 127.0.0.1:4178 启动临时开发服务器，请保持该端口空闲。测试使用桌面和手机宽度验证搜索、弹窗、审批入口、项目筛选和后退导航。测试不需要数据库或 Runtime。
