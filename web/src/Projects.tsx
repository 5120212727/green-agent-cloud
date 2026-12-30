import { useEffect, useRef, useState } from "react";
import { FolderGit2, Plus, RefreshCw } from "lucide-react";
import { ApiError } from "./api";
import type { Account } from "./auth";

export type Project = {
  id: string;
  name: string;
  repository_url: string;
  default_branch: string;
  updated_at: string;
};
const blank = {
  id: "",
  name: "",
  repository_url: "",
  default_branch: "main",
  updated_at: "",
};
type Mode = "list" | "view" | "edit" | "delete";
export function Projects({
  request: send,
  onTasks,
}: {
  request: Account["request"];
  onTasks: (id: string) => void;
}) {
  function request<T>(
    method: Parameters<Account["request"]>[0],
    id?: string,
    body?: object,
  ) {
    return send<T>(
      method,
      id ? `projects/${encodeURIComponent(id)}` : "projects",
      body,
    );
  }
  const [items, setItems] = useState<Project[]>([]);
  const [mode, setMode] = useState<Mode>("list");
  const [project, setProject] = useState(blank);
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");
  const [search, setSearch] = useState("");
  const creationKey = useRef("");
  const generation = useRef(0);
  function open(next: Mode, p = blank) {
    if (next === "edit" && !p.id)
      creationKey.current = crypto
        .getRandomValues(new Uint32Array(4))
        .join("-");
    setProject(p);
    setMode(next);
    setError("");
  }
  async function perform(action: () => Promise<() => void>) {
    const version = ++generation.current;
    setBusy(true);
    setError("");
    try {
      const commit = await action();
      if (version === generation.current) commit();
    } catch (e) {
      if (version !== generation.current) return;
      const code = e instanceof ApiError ? e.status : 0;
      setError(
        code === 409
          ? mode === "delete"
            ? "项目仍有活动任务，请在任务结束后再删除。"
            : "上次创建的内容与本次不同，请取消并刷新列表，确认后再编辑。"
          : code === 404
            ? "项目不存在或无权访问，请刷新列表。"
            : code === 400
              ? "请检查项目名称、仓库地址和默认分支。"
              : mode === "edit" && !project.id
                ? "创建结果未确认，请保持内容不变再次保存，或取消并刷新列表。"
                : "请求失败，请刷新列表确认项目状态。",
      );
    } finally {
      if (version === generation.current) setBusy(false);
    }
  }
  function load() {
    void perform(async () => {
      const data = await request<{ projects: Project[] }>("GET");
      return () => {
        setItems(data.projects);
        open("list");
      };
    });
  }
  useEffect(() => {
    load();
    return () => {
      generation.current++;
    };
  }, []);
  function detail(id: string) {
    void perform(async () => {
      const data = await request<Project>("GET", id);
      return () => open("view", data);
    });
  }
  function save(e: React.FormEvent) {
    e.preventDefault();
    if (busy) return;
    const { id, name, repository_url, default_branch } = project;
    if (!name.trim() || !default_branch.trim()) {
      setError("项目名称和默认分支不能为空。");
      return;
    }
    void perform(async () => {
      const data = await request<Project>(
        id ? "PATCH" : "POST",
        id || undefined,
        {
          ...(!id && { idempotency_key: creationKey.current }),
          name: name.trim(),
          repository_url: repository_url.trim(),
          default_branch: default_branch.trim(),
        },
      );
      return () => {
        setItems((old) =>
          id ? old.map((p) => (p.id === id ? data : p)) : [data, ...old],
        );
        setSearch("");
        open("view", data);
      };
    });
  }
  function remove() {
    void perform(async () => {
      await request("DELETE", project.id);
      return () => {
        setItems((old) => old.filter((p) => p.id !== project.id));
        open("list");
      };
    });
  }
  const visible = items.filter((p) =>
    [p.name, p.repository_url, p.default_branch].some((v) =>
      v.toLowerCase().includes(search.trim().toLowerCase()),
    ),
  );
  return (
    <section className="workspace-projects" aria-busy={busy}>
      {error && <p role="alert">{error}</p>}
      {busy && <p role="status">正在处理项目请求…</p>}
      <fieldset disabled={busy}>
        {mode === "list" ? (
          <>
            <div className="project-actions">
              <input
                aria-label="搜索项目"
                type="search"
                placeholder="搜索名称、仓库或分支"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
              <button onClick={load}>
                <RefreshCw size={16} />
                刷新列表
              </button>
              <button className="primary" onClick={() => open("edit")}>
                <Plus size={18} />
                新建项目
              </button>
            </div>
            {!busy && !error && !visible.length && (
              <div className="empty">
                {items.length
                  ? "没有匹配的项目"
                  : "暂无项目，点击“新建项目”开始。"}
              </div>
            )}
            <div className="projects">
              {visible.map((p) => (
                <button key={p.id} onClick={() => detail(p.id)}>
                  <FolderGit2 size={22} />
                  <strong>{p.name}</strong>
                  <span>{p.repository_url || "未设置仓库"}</span>
                  <small>默认分支 · {p.default_branch}</small>
                </button>
              ))}
            </div>
          </>
        ) : (
          <div className="project-panel">
            {mode === "edit" ? (
              <form onSubmit={save}>
                <h2>{project.id ? "编辑项目" : "新建项目"}</h2>
                {(
                  [
                    ["name", "项目名称", 160],
                    ["repository_url", "仓库地址（选填）", 2048],
                    ["default_branch", "默认分支", 255],
                  ] as const
                ).map(([field, label, max]) => (
                  <label key={field}>
                    {label}
                    <input
                      autoFocus={field === "name"}
                      required={field !== "repository_url"}
                      maxLength={max}
                      value={project[field]}
                      onChange={(e) =>
                        setProject({ ...project, [field]: e.target.value })
                      }
                    />
                  </label>
                ))}
                <div className="project-actions">
                  <button className="primary">保存项目</button>
                  <button type="button" onClick={() => open("list")}>
                    取消
                  </button>
                </div>
              </form>
            ) : mode === "delete" ? (
              <>
                <h2>确定删除“{project.name}”？</h2>
                <p>删除后将无法从控制台访问该项目。</p>
                <div className="project-actions">
                  <button className="danger" onClick={remove}>
                    确认删除
                  </button>
                  <button onClick={() => open("view", project)}>取消</button>
                </div>
              </>
            ) : (
              <>
                <h2>{project.name}</h2>
                <p>仓库地址：{project.repository_url || "未设置"}</p>
                <p>默认分支：{project.default_branch}</p>
                <p>更新时间：{new Date(project.updated_at).toLocaleString()}</p>
                <div className="project-actions">
                  <button
                    className="primary"
                    onClick={() => open("edit", project)}
                  >
                    编辑项目
                  </button>
                  <button
                    className="danger"
                    onClick={() => open("delete", project)}
                  >
                    删除项目
                  </button>
                  <button onClick={() => onTasks(project.id)}>查看任务</button>
                  <button onClick={() => open("list")}>返回列表</button>
                </div>
              </>
            )}
          </div>
        )}
      </fieldset>
    </section>
  );
}
