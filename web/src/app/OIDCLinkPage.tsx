import { useEffect, useState, type FormEvent } from "react";
import { ApiFailure, bindOIDC, oidcPending, registerOIDC, verifyOIDCAccount, type OIDCPending } from "../data/api";
import { Button } from "../design/Button";
import { Field, Input, Notice } from "../design/Form";
import { loginError } from "./LoginPage";

type Step = "choose" | "methods" | "register" | "password" | "ldap" | "confirm";
const methods = { password: "用户名密码", ldap: "LDAP", gitlab: "GitLab" };
const titles = {
  choose: "设置 DevPods 账号",
  methods: "验证已有账号",
  register: "创建新账号",
  password: "使用用户名密码验证",
  ldap: "使用 LDAP 验证",
  confirm: "确认绑定",
};

export function OIDCLinkPage() {
  const [pending, setPending] = useState<OIDCPending>();
  const [step, setStep] = useState<Step>("choose");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    oidcPending()
      .then((p) => {
        setPending(p);
        if (new URLSearchParams(window.location.search).get("error") === "gitlab") {
          setStep("methods");
          setError("GitLab 未能验证可绑定的已有账号，请重试或选择其他方式。");
        } else if (p.proof) setStep("confirm");
      })
      .catch(() => setError("无法读取登录状态，请重新登录"));
  }, []);

  const go = (next: Step) => {
    setUsername("");
    setPassword("");
    setError("");
    setStep(next);
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!pending || busy) return;
    setBusy(true);
    setError("");
    try {
      if (step === "password" || step === "ldap") {
        setPending(await verifyOIDCAccount(pending.flow, step, username, password));
        go("confirm");
        return;
      }
      if (step === "register") await registerOIDC(pending.flow, username);
      else if (step === "confirm") await bindOIDC(pending.flow, pending.proof);
      else return;
      window.location.href = "/";
    } catch (err) {
      if (err instanceof ApiFailure && err.code === "OIDC_EXPIRED") setPending(undefined);
      setError(loginError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <main className="grid min-h-dvh place-items-center bg-paper px-4">
      <div className="w-full max-w-sm">
        <div className="mb-6 text-center text-lg font-semibold"><span className="text-accent">◈</span> <span className="mono">devpod</span></div>
        <div className="space-y-4 rounded-lg border border-line bg-surface p-6">
          {pending ? (
            <>
              <header className="space-y-1">
                <h1 className="text-base font-semibold">{titles[step]}</h1>
                {pending.displayName && <p className="break-words text-sm">{pending.provider} 姓名 · {pending.displayName}</p>}
                <p className="break-all text-xs text-muted">已验证 {pending.provider} 身份 · {pending.subject}</p>
              </header>
              {step === "choose" && (
                <div className="space-y-3">
                  {pending.password || pending.ldap || pending.gitlab ? (
                    <button className="w-full rounded-md border border-line-strong p-3 text-left hover:bg-sunk" onClick={() => go("methods")}>
                      <span className="block text-sm font-medium">绑定已有账号</span>
                      <span className="text-xs text-muted">保留原有 DevPod、SSH 公钥、配额和权限</span>
                    </button>
                  ) : <Notice tone="warm">未配置旧账号验证方式。如需绑定已有账号，请联系管理员。</Notice>}
                  <button className="w-full rounded-md border border-line-strong p-3 text-left hover:bg-sunk" onClick={() => go("register")}>
                    <span className="block text-sm font-medium">创建新账号</span>
                    <span className="text-xs text-muted">选择一个新用户名，无需设置密码</span>
                  </button>
                </div>
              )}
              {step === "methods" && (
                <div className="space-y-2">
                  {pending.gitlab && <a className="flex h-8 items-center justify-center rounded-md border border-line-strong text-sm hover:bg-sunk" href="/auth/login">使用 GitLab 验证</a>}
                  {(["ldap", "password"] as const).map((m) => pending[m] && (
                    <Button key={m} className="w-full" size="md" onClick={() => go(m)}>{titles[m]}</Button>
                  ))}
                </div>
              )}
              {step !== "methods" && step !== "choose" && (
                <form className="space-y-4" onSubmit={submit}>
                  {step === "confirm" ? (
                    <div className="space-y-2 text-sm">
                      <p>DevPods 账号 <strong className="mono">{pending.username}</strong> 已通过 {pending.method && methods[pending.method]} 验证。</p>
                      <p className="text-muted">确认后，使用此 {pending.provider} 身份即可登录该账号。</p>
                    </div>
                  ) : (
                    <>
                      <Field label="DevPods 用户名">
                        <Input required autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)}
                          maxLength={32} pattern={step === "register" ? "[a-z0-9]([a-z0-9\\-]*[a-z0-9])?" : undefined} />
                      </Field>
                      {step === "register" ? (
                        <p className="text-xs text-muted">最多 32 个字符，可用小写字母、数字和连字符，首尾不能为连字符。</p>
                      ) : (
                        <Field label={step === "ldap" ? "LDAP 密码" : "原账号密码"}>
                          <Input required type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
                        </Field>
                      )}
                    </>
                  )}
                  <Button type="submit" className="w-full" variant="primary" size="md" disabled={busy}>
                    {busy ? "处理中…" : step === "register" ? "创建并登录" : step === "confirm" ? "确认绑定" : "验证账号"}
                  </Button>
                </form>
              )}
              {step !== "choose" && (
                <Button variant="ghost" className="w-full" disabled={busy} onClick={() => go(step === "password" || step === "ldap" ? "methods" : "choose")}>返回</Button>
              )}
            </>
          ) : !error && <p className="text-sm text-muted">正在读取登录身份…</p>}
          {error && <Notice>{error}</Notice>}
          <a className="block text-center text-xs text-muted hover:text-ink" href="/login">返回登录页</a>
        </div>
      </div>
    </main>
  );
}
