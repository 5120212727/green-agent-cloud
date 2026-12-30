export const projects = ["green-agent-cloud", "web-console", "runtime-core"];
export const states = ["运行中", "待审批", "已完成", "已失败"];
export const tasks = [
  ["优化 SSE 事件流的断线重连逻辑", 0, 0, "Executor", "刚刚"],
  ["更新控制台的项目配置文件", 1, 1, "Executor", "3 分钟前"],
  ["补充审批请求的集成测试", 0, 2, "Reviewer", "18 分钟前"],
  ["检查工具调用的权限策略", 2, 0, "Planner", "26 分钟前"],
  ["整理多 Agent 协作流程文档", 2, 2, "Reviewer", "1 小时前"],
  ["修复移动端导航栏样式", 1, 3, "Executor", "2 小时前"],
  ["验证任务取消与租约恢复", 0, 2, "Reviewer", "3 小时前"],
  ["生成工作区使用说明", 1, 2, "Reviewer", "昨天"],
].map(([title, project, status, agent, time], i) => ({
  id: 128 - i,
  title: String(title),
  project: projects[Number(project)],
  status: Number(status),
  agent: String(agent),
  time: String(time),
}));
export type Task = (typeof tasks)[number];
