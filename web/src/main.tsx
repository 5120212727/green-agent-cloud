import { useEffect, useState, useRef } from "react";
import { createRoot } from "react-dom/client";
import {
  Leaf,
  LayoutDashboard,
  FolderGit2,
  ListChecks,
  ShieldCheck,
  Menu,
  Search,
  ArrowRight,
  ChevronRight,
  Loader,
  CircleCheck,
  CircleX,
  Clock3,
  X,
  PanelLeft,
  LogOut,
} from "lucide-react";
import { projects, states, tasks, type Task } from "./demo";
import { Tasks } from "./Tasks";
import { Projects } from "./Projects";
import { Landscape } from "./Landscape";
import "./style.css";
import { AuthGate, type Account } from "./auth";

const routes = ["overview", "projects", "tasks", "approvals"];
const labels = ["工作概览", "项目管理", "任务列表", "审批中心"];
const icons = [LayoutDashboard, FolderGit2, ListChecks, ShieldCheck];
const badges = [Loader, Clock3, CircleCheck, CircleX];
const waiting = tasks.filter((t) => t.status === 1).length;
function current() {
  return Math.max(0, routes.indexOf(location.hash.slice(1)));
}
function App({ user, logout, request }: Account) {
  const [projectId, choose] = useState("");
  const [page, setPage] = useState(current);
  const [open, setOpen] = useState(false);
  const [compact, setCompact] = useState(false);
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState("");
  const [selected, select] = useState<Task>();
  const dialog = useRef<HTMLDialogElement>(null);
  function reset() {
    setQuery("");
    setStatus("");
  }
  useEffect(() => {
    function navigate() {
      setPage(current());
      setOpen(false);
      reset();
      dialog.current?.close();
      window.scrollTo(0, 0);
    }
    function escape(e: KeyboardEvent) {
      if (e.key === "Escape") setOpen(false);
    }
    window.addEventListener("hashchange", navigate);
    window.addEventListener("keydown", escape);
    return () => {
      window.removeEventListener("hashchange", navigate);
      window.removeEventListener("keydown", escape);
    };
  }, []);
  useEffect(() => {
    document.title = labels[page] + " · Green Agent";
    if (selected) dialog.current?.showModal();
  }, [page, selected]);
  const rows = tasks.filter(
    (t) =>
      (page !== 3 || t.status === 1) &&
      (!status || states[t.status] === status) &&
      [t.title, t.project, "#" + t.id]
        .join(" ")
        .toLowerCase()
        .includes(query.trim().toLowerCase()),
  );
  return (
    <div
      className={"app " + (compact ? "compact " : "") + (open ? "open" : "")}
    >
      {open && (
        <button
          className="veil"
          aria-label="关闭导航"
          onClick={() => setOpen(false)}
        />
      )}
      <aside id="nav">
        <div className="brand">
          <b>
            <Leaf size={22} />
          </b>
          <strong>Green Agent</strong>
        </div>
        <small>工作空间</small>
        <nav>
          {routes.map((r, i) => {
            const Icon = icons[i];
            return (
              <a
                key={r}
                title={labels[i]}
                aria-label={labels[i]}
                aria-current={i === page ? "page" : undefined}
                href={"#" + r}
                onClick={() => {
                  reset();
                  setOpen(false);
                }}
              >
                <Icon size={19} />
                <span>{labels[i]}</span>
                {i === 3 && (page === 0 || page === 3) && <em>{waiting}</em>}
              </a>
            );
          })}
        </nav>
        <div className="foot">
          <button title="退出登录" aria-label="退出登录" onClick={logout}>
            <LogOut size={19} />
            <span>退出登录</span>
          </button>
        </div>
      </aside>
      <main>
        <header>
          <button
            className="desktop"
            aria-label="折叠导航"
            aria-expanded={!compact}
            onClick={() => setCompact(!compact)}
          >
            <PanelLeft size={19} />
          </button>
          <button
            className="mobile"
            aria-label="打开导航"
            aria-expanded={open}
            aria-controls="nav"
            onClick={() => setOpen(true)}
          >
            <Menu size={21} />
          </button>
          控制台 <ChevronRight size={14} />
          <strong>{labels[page]}</strong>
          {(page === 0 || page === 3) && <span className="demo">演示数据</span>}
          <strong className="account" title={user.email}>
            {user.username}
          </strong>
        </header>
        <article>
          {page === 0 ? (
            <>
              <section className="hero">
                <Landscape />
                <div>
                  <h1>工作概览</h1>
                  <p>
                    {projects.length} 个项目中有{" "}
                    {tasks.filter((t) => !t.status).length} 个任务正在运行，
                    {waiting} 个工具调用等待审批。
                  </p>
                  <a href="#approvals">
                    查看待审批 <ArrowRight size={16} />
                  </a>
                </div>
              </section>
              <div className="metrics">
                {states.map((s, i) => {
                  const Icon = badges[i];
                  return (
                    <button
                      key={s}
                      aria-pressed={status === s}
                      onClick={() => setStatus(status === s ? "" : s)}
                    >
                      <i className={"s" + i}>
                        <Icon size={20} />
                      </i>
                      <span>{s}</span>
                      <strong>
                        {tasks.filter((t) => t.status === i).length}
                      </strong>
                    </button>
                  );
                })}
              </div>
            </>
          ) : (
            <h1>{labels[page]}</h1>
          )}
          {page === 1 ? (
            <Projects
              key={user.id}
              request={request}
              onTasks={(id) => {
                choose(id);
                location.hash = "tasks";
              }}
            />
          ) : page === 2 ? (
            <Tasks
              key={user.id}
              request={request}
              initial={projectId}
              choose={choose}
            />
          ) : (
            <section className="list">
              <div className="toolbar">
                <h2>
                  {page === 3
                    ? "待审批调用"
                    : page === 0
                      ? "最近任务"
                      : "任务记录"}
                </h2>
                <label>
                  <Search size={17} />
                  <input
                    type="search"
                    aria-label="搜索任务"
                    placeholder="搜索任务或项目"
                    value={query}
                    onChange={(e) => setQuery(e.target.value)}
                  />
                </label>
                {page !== 3 && (
                  <select
                    aria-label="任务状态"
                    value={status}
                    onChange={(e) => setStatus(e.target.value)}
                  >
                    <option value="">全部状态</option>
                    {states.map((s) => (
                      <option key={s}>{s}</option>
                    ))}
                  </select>
                )}
              </div>
              <div className="row heading">
                <span>任务名称</span>
                <span>所属项目</span>
                <span>状态</span>
                <span>更新时间</span>
              </div>
              {rows.map((t) => (
                <button key={t.id} className="row" onClick={() => select(t)}>
                  <strong>{t.title}</strong>
                  <span>{t.project}</span>
                  <em className={"s" + t.status}>{states[t.status]}</em>
                  <span>{t.time}</span>
                  <ChevronRight size={16} />
                </button>
              ))}
              {!rows.length && (
                <div className="empty">
                  没有匹配的任务 <button onClick={reset}>清除筛选</button>
                </div>
              )}
              <footer>共 {rows.length} 条记录</footer>
            </section>
          )}
        </article>
      </main>
      <dialog
        ref={dialog}
        aria-labelledby="detail"
        onClose={() => select(undefined)}
      >
        {selected && (
          <>
            <button
              aria-label="关闭详情"
              onClick={() => dialog.current?.close()}
            >
              <X size={19} />
            </button>
            <small>演示任务 #{selected.id}</small>
            <h2 id="detail">{selected.title}</h2>
            <p>
              {selected.project} · {selected.agent}
            </p>
            <em className={"s" + selected.status}>{states[selected.status]}</em>
            {selected.status === 1 && (
              <p>工具：write · 等待人工审批（只读演示）</p>
            )}
          </>
        )}
      </dialog>
    </div>
  );
}
createRoot(document.getElementById("root")!).render(
  <AuthGate>
    {(account) => <App key={account.user.id} {...account} />}
  </AuthGate>,
);
