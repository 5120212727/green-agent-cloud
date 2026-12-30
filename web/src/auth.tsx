import { useEffect, useRef, useState, type ReactNode } from "react";
import { api, ApiError, type ProjectMethod } from "./api";
export type User = { id: string; username: string; email: string };
export type Account = {
  user: User;
  logout: () => void;
  projectRequest: <T>(
    method: ProjectMethod,
    id?: string,
    body?: object,
  ) => Promise<T>;
};
const key = "green-agent.console.token";
// An empty token before and after another tab's login/logout is not the same state.
const revisionKey = "green-agent.console.auth-revision";
function persist(token: string | null) {
  localStorage.setItem(
    revisionKey,
    crypto.getRandomValues(new Uint32Array(4)).join("-"),
  );
  if (token) localStorage.setItem(key, token);
  else localStorage.removeItem(key);
}
type Session = { user: User; expires_at: string };
export function AuthGate({
  children,
}: {
  children: (a: Account) => ReactNode;
}) {
  const [token, setToken] = useState(() => localStorage.getItem(key));
  const [session, setSession] = useState<Session>();
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [attempt, retry] = useState(0);
  function change(next: string | null) {
    setSession(undefined);
    setError("");
    setNotice("");
    setToken(next);
  }
  function clear(value: string, message: string) {
    if (localStorage.getItem(key) !== value) return;
    persist(null);
    change(null);
    setNotice(message);
  }
  useEffect(() => {
    function sync(e: StorageEvent) {
      if (e.key !== key && e.key !== null) return;
      const next = localStorage.getItem(key);
      if (next !== token) change(next);
    }
    window.addEventListener("storage", sync);
    return () => window.removeEventListener("storage", sync);
  }, [token]);
  useEffect(() => {
    if (!token) return;
    let active = true,
      checking = false,
      timer: number | undefined;
    async function verify() {
      if (!token || checking) return;
      checking = true;
      try {
        const info = await api<Session>("auth/me", undefined, token);
        if (!active || localStorage.getItem(key) !== token) return;
        const ttl = Date.parse(info.expires_at) - Date.now();
        if (!Number.isFinite(ttl) || !info.user?.id)
          throw new Error("invalid session");
        if (ttl <= 0) {
          clear(token, "登录已过期，请重新登录");
          return;
        }
        window.clearTimeout(timer);
        timer = window.setTimeout(
          () => clear(token, "登录已过期，请重新登录"),
          Math.min(ttl, 2147483647),
        );
        setSession(info);
        setError("");
      } catch (err) {
        if (!active || localStorage.getItem(key) !== token) return;
        if (err instanceof ApiError && err.status === 401)
          clear(token, "会话已失效，请重新登录");
        else {
          setSession(undefined);
          setError("无法验证会话，请检查网络或 API 服务。");
        }
      } finally {
        checking = false;
      }
    }
    void verify();
    window.addEventListener("focus", verify);
    const poll = window.setInterval(verify, 60000);
    return () => {
      active = false;
      window.clearInterval(poll);
      window.clearTimeout(timer);
      window.removeEventListener("focus", verify);
    };
  }, [token, attempt]);
  async function logout() {
    if (!token) return;
    clear(token, "");
    try {
      await api("auth/logout", {}, token);
    } catch (err) {
      if (
        !localStorage.getItem(key) &&
        !(err instanceof ApiError && err.status === 401)
      )
        setNotice("已在本机退出，服务端会话撤销未确认。");
    }
  }
  useEffect(() => {
    if (!session) document.title = "登录 · Green Agent";
  }, [session]);
  if (!token)
    return (
      <Login
        notice={notice}
        onLoggedIn={(value) => {
          persist(value);
          change(value);
        }}
      />
    );
  if (!session)
    return (
      <div className="auth-screen">
        <div className="auth-card" role="status">
          {error || "正在验证会话…"}
          {error && (
            <>
              <button
                className="primary"
                onClick={() => {
                  setError("");
                  retry((n) => n + 1);
                }}
              >
                重新连接
              </button>
              <button className="switch" onClick={logout}>
                退出登录
              </button>
            </>
          )}
        </div>
      </div>
    );
  const credential = token;
  const revision = localStorage.getItem(revisionKey);
  async function projectRequest<T>(
    method: ProjectMethod,
    id?: string,
    body?: object,
  ): Promise<T> {
    const current = () =>
      localStorage.getItem(key) === credential &&
      localStorage.getItem(revisionKey) === revision;
    if (!current()) throw new Error("Session changed");
    try {
      const data = await api<T>(
        id
          ? (("projects/" + encodeURIComponent(id)) as `projects/${string}`)
          : "projects",
        body,
        credential,
        method,
      );
      if (!current()) throw new Error("Session changed");
      return data;
    } catch (err) {
      if (current() && err instanceof ApiError && err.status === 401)
        clear(credential, "会话已失效，请重新登录");
      throw err;
    }
  }
  return <>{children({ user: session.user, logout, projectRequest })}</>;
}
function Login({
  onLoggedIn,
  notice,
}: {
  onLoggedIn: (token: string) => void;
  notice: string;
}) {
  const [mode, setMode] = useState<"login" | "register">("login");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [username, setUsername] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  async function submit(e: React.FormEvent) {
    e.preventDefault();
    if (mode === "register" && !username.trim()) {
      setMessage("请输入用户名");
      return;
    }
    const size = new TextEncoder().encode(password).length;
    if (size < 8 || size > 72) {
      setMessage("密码长度应为 8 至 72 字节");
      return;
    }
    setBusy(true);
    setMessage("");
    try {
      if (mode === "register") {
        await api("auth/register", { username, email, password });
        setMessage("账号已创建，请登录");
        setMode("login");
      } else {
        const revision = localStorage.getItem(revisionKey);
        const result = await api<{ token: string; user: User }>("auth/login", {
          email,
          password,
        });
        if (!result.token) throw new Error("missing token");
        const current = localStorage.getItem(key);
        if (
          !mounted.current ||
          current ||
          revision !== localStorage.getItem(revisionKey)
        ) {
          // Only revoke the discarded response's own session.
          if (current !== result.token)
            void api("auth/logout", {}, result.token).catch(() => {});
          return;
        }
        onLoggedIn(result.token);
      }
    } catch (err) {
      setMessage(
        (err as ApiError).status === 401
          ? "邮箱或密码不正确"
          : (err as ApiError).status === 409
            ? "该邮箱已注册"
            : "请求失败，请检查输入后重试",
      );
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="auth-screen">
      <div className="auth-card">
        <div className="brand auth-brand">
          <b>G</b>
          <strong>Green Agent</strong>
        </div>
        <h1>{mode === "login" ? "欢迎回来" : "创建控制台账号"}</h1>
        <p>
          {mode === "login"
            ? "登录后浏览控制台演示数据。"
            : "创建一个本地控制台账号。"}
        </p>
        <form onSubmit={submit}>
          {mode === "register" && (
            <input
              aria-label="用户名"
              required
              autoComplete="username"
              maxLength={80}
              placeholder="用户名"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
            />
          )}
          <input
            aria-label="邮箱"
            required
            type="email"
            autoComplete="email"
            maxLength={254}
            placeholder="邮箱"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
          />
          <input
            aria-label="密码"
            required
            autoComplete={
              mode === "login" ? "current-password" : "new-password"
            }
            type="password"
            placeholder="密码（8 至 72 字节）"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
          {(message || notice) && (
            <div role="status" className="form-message">
              {message || notice}
            </div>
          )}
          <button className="primary" disabled={busy}>
            {busy ? "处理中…" : mode === "login" ? "登录" : "创建账号"}
          </button>
        </form>
        <button
          className="switch"
          disabled={busy}
          onClick={() => {
            setMode(mode === "login" ? "register" : "login");
            setMessage("");
          }}
        >
          {mode === "login" ? "还没有账号？创建一个" : "已有账号？返回登录"}
        </button>
      </div>
    </div>
  );
}
