import { useEffect, useState, useRef } from "react";
import type { Account } from "./auth";
import type { Project } from "./Projects";
import { ApiError } from "./api";
const states: Record<string, string> = {
  pending: "等待执行",
  planning: "规划中",
  running: "运行中",
  reviewing: "审核中",
  waiting_approval: "等待审批",
  completed: "已完成",
  failed: "失败",
  cancelled: "已取消",
  timeout: "已超时",
};
type Task = {
  id: string;
  title: string;
  prompt: string;
  branch: string;
  model: string;
  max_steps: number;
  status: string;
  created_at: string;
  attempt_count: number;
};
type Request = Account["request"];
export function Tasks({
  request,
  initial,
  choose,
}: {
  request: Request;
  initial: string;
  choose: (id: string) => void;
}) {
  const [projects, set] = useState<Project[]>();
  const [error, fail] = useState(false);
  const [retry, reload] = useState(0);
  useEffect(() => {
    let active = true;
    request<{ projects: Project[] }>("GET", "projects")
      .then((data) => {
        if (active) set(data.projects);
      })
      .catch(() => {
        if (active) fail(true);
      });
    return () => {
      active = false;
    };
  }, [retry]);
  function refresh() {
    fail(false);
    set(undefined);
    reload((n) => n + 1);
  }
  if (error)
    return (
      <div role="alert">
        项目加载失败<button onClick={refresh}>重试</button>
      </div>
    );
  if (!projects) return <p role="status">正在加载项目…</p>;
  const project = projects.find((p) => p.id === initial) ?? projects[0];
  if (!project)
    return (
      <div className="project-panel">
        暂无项目，请先创建项目。<a href="#projects">前往项目管理</a>
      </div>
    );
  return (
    <section className="workspace-projects task-page">
      <div className="project-actions">
        <label>
          所属项目
          <select value={project.id} onChange={(e) => choose(e.target.value)}>
            {projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} · {p.id.slice(0, 8)}
              </option>
            ))}
          </select>
        </label>
        <button onClick={refresh}>刷新项目</button>
      </div>
      <ProjectTasks key={project.id} project={project} request={request} />
    </section>
  );
}
function ProjectTasks({
  project,
  request,
}: {
  project: Project;
  request: Request;
}) {
  const path = `projects/${encodeURIComponent(project.id)}/tasks` as const;
  const [rows, setRows] = useState<Task[]>();
  const [selected, select] = useState<Task>();
  const [creating, create] = useState(false);
  const [busy, setBusy] = useState(true);
  const [message, notify] = useState("");
  const [query, search] = useState("");
  const [status, filter] = useState("");
  const key = useRef("");
  const active = useRef(true);
  async function perform(
    action: () => Promise<void>,
    fallback = "请求失败，请重试。",
  ) {
    setBusy(true);
    notify("");
    try {
      await action();
    } catch (e) {
      const code = e instanceof ApiError ? e.status : 0;
      notify(
        code === 404
          ? "项目或任务不存在，请刷新项目。"
          : code === 409
            ? "任务内容已改变，请恢复原内容重试，或返回列表核实。"
            : code === 400
              ? "任务参数无效，请检查输入。"
              : fallback,
      );
    } finally {
      setBusy(false);
    }
  }
  function list() {
    select(undefined);
    create(false);
    setRows(undefined);
    void perform(async () =>
      setRows((await request<{ tasks: Task[] }>("GET", path)).tasks),
    );
  }
  useEffect(() => {
    active.current = true;
    list();
    return () => {
      active.current = false;
    };
  }, []);
  function detail(id: string) {
    void perform(async () =>
      select(await request<Task>("GET", `tasks/${encodeURIComponent(id)}`)),
    );
  }
  function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (busy) return;
    const form = new FormData(e.currentTarget);
    const field = (k: string) => String(form.get(k) ?? "");
    const prompt = field("prompt");
    if (
      !prompt.trim() ||
      [prompt, field("title"), field("model"), field("branch")].some((v) =>
        v.includes("\0"),
      )
    ) {
      notify("请填写任务描述，所有字段均不能包含空字符。");
      return;
    }
    void perform(async () => {
      const result = await request<{ task_id: string; run_id: string }>(
        "POST",
        path,
        {
          prompt,
          title: field("title").trim(),
          model: field("model").trim(),
          branch: field("branch").trim() || project.default_branch,
          max_steps: Number(field("steps")),
          idempotency_key: key.current,
        },
      );
      if (!active.current) return;
      create(false);
      setRows(undefined);
      search("");
      filter("");
      notify("已提交任务 · 运行 ID：" + result.run_id);
      try {
        select(await request<Task>("GET", `tasks/${result.task_id}`));
      } catch {
        notify("任务已提交，请刷新列表查看。任务 ID：" + result.task_id);
      }
    }, "提交结果未确认，请在当前表单原样重试，或返回列表核实。");
  }
  function cancel(task: Task) {
    if (!window.confirm("确认取消任务“" + task.title + "”？")) return;
    void perform(async () => {
      const endpoint = `tasks/${encodeURIComponent(task.id)}` as const;
      const result = await request<{ accepted: boolean }>(
        "POST",
        `${endpoint}/cancel`,
        {},
      );
      if (!active.current) return;
      notify(
        result.accepted
          ? "已提交取消请求。"
          : "任务状态已变化，未接受取消请求。",
      );
      select(await request<Task>("GET", endpoint));
    }, "取消结果未确认，请刷新详情。");
  }
  const visible = rows?.filter(
    (t) =>
      (!status || t.status === status) &&
      [t.title, t.prompt, t.id, t.branch]
        .join(" ")
        .toLowerCase()
        .includes(query.trim().toLowerCase()),
  );
  return (
    <>
      <p role="status">{busy ? "正在处理任务请求…" : message}</p>
      <fieldset disabled={busy}>
        {creating ? (
          <form className="project-panel" onSubmit={submit}>
            <h2>新建任务</h2>
            <label>
              任务标题（选填）
              <input name="title" maxLength={255} />
            </label>
            <label>
              任务描述
              <textarea name="prompt" required maxLength={100000} rows={6} />
            </label>
            <label>
              分支
              <input
                name="branch"
                defaultValue={project.default_branch}
                maxLength={255}
              />
            </label>
            <label>
              模型（选填）
              <input name="model" maxLength={255} />
            </label>
            <label>
              最大步数（留空使用默认值）
              <input name="steps" type="number" min={1} max={500} />
            </label>
            <div className="project-actions">
              <button className="primary">提交任务</button>
              <button type="button" onClick={list}>
                返回列表
              </button>
            </div>
          </form>
        ) : selected ? (
          <div className="project-panel">
            <h2>{selected.title}</h2>
            <p>
              {states[selected.status] ?? selected.status} · {selected.branch} ·{" "}
              {new Date(selected.created_at).toLocaleString()}
            </p>
            <p>任务 ID：{selected.id}</p>
            <p>
              模型：{selected.model || "默认"} · 最大步数：
              {selected.max_steps || "默认"} · 尝试次数：
              {selected.attempt_count}
            </p>
            <p style={{ whiteSpace: "pre-wrap" }}>{selected.prompt}</p>
            <div className="project-actions">
              <button onClick={list}>返回列表</button>
              <button onClick={() => detail(selected.id)}>刷新详情</button>
              {!["completed", "failed", "cancelled", "timeout"].includes(
                selected.status,
              ) && (
                <button className="danger" onClick={() => cancel(selected)}>
                  取消任务
                </button>
              )}
            </div>
          </div>
        ) : (
          <>
            <div className="project-actions">
              <input
                type="search"
                aria-label="搜索任务"
                placeholder="搜索标题、描述、分支或 ID"
                value={query}
                onChange={(e) => search(e.target.value)}
              />
              <select
                aria-label="任务状态"
                value={status}
                onChange={(e) => filter(e.target.value)}
              >
                <option value="">全部状态</option>
                {Object.entries(states).map(([v, label]) => (
                  <option key={v} value={v}>
                    {label}
                  </option>
                ))}
              </select>
              <button onClick={list}>刷新列表</button>
              <button
                className="primary"
                onClick={() => {
                  key.current = crypto
                    .getRandomValues(new Uint32Array(4))
                    .join("-");
                  notify("");
                  create(true);
                }}
              >
                新建任务
              </button>
            </div>
            {visible && (
              <div className="list">
                {visible.map((t) => (
                  <button
                    className="task-line"
                    key={t.id}
                    onClick={() => detail(t.id)}
                  >
                    <strong>{t.title}</strong>
                    <span>{t.branch}</span>
                    <span>{states[t.status] ?? t.status}</span>
                    <small>{new Date(t.created_at).toLocaleString()}</small>
                  </button>
                ))}
                {!visible.length && (
                  <div className="empty">
                    {rows?.length ? "没有匹配的任务" : "此项目暂无任务"}
                  </div>
                )}
              </div>
            )}
          </>
        )}
      </fieldset>
    </>
  );
}
