import { useEffect, useState, type FormEvent } from "react";
import { authConfig, passwordLogin, ApiFailure, type AuthConfig } from "../data/api";
import { Button } from "../design/Button";
import { Field, Input, Notice } from "../design/Form";

/** loginError: a failed sign-in said plainly. */
export function loginError(e: unknown): string {
  if (!(e instanceof ApiFailure)) return String(e);
  if (e.body.code === "UNAUTHORIZED") return "用户名或密码不对";
  if (e.body.code === "TOO_MANY_ATTEMPTS") {
    const secs = (e.body.detail as { retryAfter?: number } | undefined)?.retryAfter ?? 0;
    return `登录失败次数过多，请 ${secs >= 60 ? `${Math.ceil(secs / 60)} 分钟` : `${Math.max(secs, 1)} 秒`}后再试`;
  }
  return e.body.message;
}

/** Login (UI spec §5.11): password, GitLab or both, per /api/auth/config. */
export function LoginPage() {
  const [cfg, setCfg] = useState<AuthConfig | null>(null);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // where sign-in is by an OIDC provider: the password form, for admins, on request
  const [adminForm, setAdminForm] = useState(false);

  useEffect(() => {
    authConfig()
      .then(setCfg)
      .catch(() => setErr("登录配置加载失败，请刷新页面重试"));
  }, []);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setErr(null);
    setBusy(true);
    try {
      await passwordLogin(username, password);
      window.location.href = "/";
    } catch (e) {
      setErr(loginError(e));
      setBusy(false);
    }
  };

  return (
    <main className="grid min-h-dvh place-items-center bg-paper px-4">
      <div className="w-full max-w-xs">
        <div className="mb-6 flex items-center justify-center gap-2">
          <span className="text-lg text-accent" aria-hidden="true">
            ◈
          </span>
          <span className="mono text-lg font-semibold">devpod</span>
        </div>
        <div className="space-y-4 rounded-lg border border-line bg-surface p-5">
          {cfg?.oidc && (
            <a href="/auth/oidc/login" className="flex h-9 items-center justify-center rounded-md bg-accent text-sm font-medium text-white hover:bg-accent-hi">
              使用 {cfg.oidcName || "OIDC"} 登录
            </a>
          )}
          {!cfg && err && <Notice>{err}</Notice>}
          {cfg?.oidc && cfg.adminPassword && !adminForm && (
            <button type="button" className="block w-full text-center text-xs text-muted hover:text-ink" onClick={() => setAdminForm(true)}>
              管理员密码登录
            </button>
          )}
          {(cfg?.password || (cfg?.adminPassword && adminForm)) && (
            <form onSubmit={submit} className="space-y-3">
              <Field label="用户名">
                <Input value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" className="mono" required />
              </Field>
              <Field label="密码">
                <Input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" required />
              </Field>
              {err && <Notice>{err}</Notice>}
              <Button type="submit" variant="primary" size="md" className="w-full" disabled={busy}>
                {busy ? "登录中…" : "登录"}
              </Button>
            </form>
          )}
          {cfg?.password && cfg?.oauth && <div className="text-center text-[11px] text-faint">或</div>}
          {cfg?.oauth && (
            <a
              href="/auth/login"
              className="flex h-8 w-full items-center justify-center rounded-md border border-line-strong text-sm font-medium hover:bg-sunk"
            >
              使用 GitLab 登录
            </a>
          )}
          {cfg && !cfg.oidc && !cfg.password && !cfg.oauth && <Notice tone="warm">没有启用任何登录方式，请检查服务端配置。</Notice>}
        </div>
      </div>
    </main>
  );
}
