// Account details and credentials. Only locally managed credentials are editable.
import { useEffect, useState } from "react";
import { changePassword, getPubkeys, putPubkeys, ApiFailure, type KeyView, type Me } from "../../data/api";
import { useMe } from "../../data/queries";
import { Button } from "../../design/Button";
import { Field, Input, Textarea } from "../../design/Form";
import { Panel } from "../../design/Panel";
import { fmtTime } from "../../lib/reservations";
import { Tokens } from "./Tokens";
import { Registries } from "./Registries";
import { Cli } from "./Cli";

const loginMethods = { password: "用户名密码", ldap: "LDAP", oauth: "GitLab" };

function Profile({ me }: { me: Me }) {
  const provider = me.oidcName || "OIDC";
  const fields = [
    ["用户名", me.user],
    ["显示名", me.displayName?.trim() || "未设置"],
    ["登录方式", me.loginMethod === "oidc" ? provider : me.loginMethod ? loginMethods[me.loginMethod] : "未记录"],
  ];
  if (me.features.oidcAuth) fields.push([`${provider} 姓名`, me.oidcDisplayName?.trim() || "暂未同步"]);

  return (
    <Panel
      title="个人信息"
      actions={
        <div className="flex items-center gap-2 text-xs text-muted">
          账号角色
          <span className="rounded bg-sunk px-2 py-0.5 text-ink">{me.admin ? "管理员" : "普通用户"}</span>
        </div>
      }
    >
      <dl className="grid gap-x-6 gap-y-3 p-3 text-xs sm:grid-cols-2">
        {fields.map(([label, value]) => (
          <div key={label} className="flex min-w-0 gap-3">
            <dt className="w-20 shrink-0 text-muted">{label}</dt>
            <dd className="min-w-0 break-all text-ink">{value}</dd>
          </div>
        ))}
      </dl>
    </Panel>
  );
}

function Keys({ editable }: { editable: boolean }) {
  const [text, setText] = useState("");
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [keys, setKeys] = useState<KeyView[] | null>(null);
  const load = (fill: boolean) =>
    getPubkeys()
      .then((r) => {
        if (fill) setText((r.pubkeys ?? []).join("\n"));
        setKeys(r.keys ?? []);
      })
      .catch(() => {});
  useEffect(() => {
    void load(true);
  }, []);
  const save = async () => {
    setMsg(null);
    try {
      const keys = text
        .split("\n")
        .map((l) => l.trim())
        .filter(Boolean);
      await putPubkeys(keys);
      setMsg({ ok: true, text: `已保存 ${keys.length} 个公钥` });
      void load(false);
    } catch (e) {
      setMsg({ ok: false, text: e instanceof ApiFailure ? e.body.message : String(e) });
    }
  };
  return (
    <div className="space-y-2 p-3">
      {keys && keys.length > 0 && (
        <table className="w-full border-collapse text-xs" aria-label="我的公钥">
          <thead>
            <tr className="h-6 border-b border-line text-left text-[11px] text-muted">
              <th className="font-normal">公钥</th>
              <th className="font-normal">指纹</th>
              <th className="font-normal">最近使用</th>
            </tr>
          </thead>
          <tbody>
            {keys.map((k) => {
              const [type, , ...comment] = k.key.split(/\s+/);
              return (
                <tr key={k.fingerprint} className="border-b border-line last:border-0">
                  <td className="py-1 pr-3 whitespace-nowrap">
                    <span className="mono">{type || "—"}</span>
                    {comment.length > 0 && <span className="ml-2 text-muted">{comment.join(" ")}</span>}
                  </td>
                  <td className="mono py-1 pr-3 break-all text-muted">{k.fingerprint}</td>
                  <td className="py-1 whitespace-nowrap">{k.lastUsed ? <span className="mono">{fmtTime(k.lastUsed)}</span> : <span className="text-faint">90 天内未使用</span>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
      {!editable && keys && keys.length === 0 && <p className="text-xs text-faint">最近 90 天没有用公钥登录过。</p>}
      {!editable && <p className="text-[11px] text-muted">公钥由外部系统管理（如 LDAP）。</p>}
      {editable && (
        <Textarea
          aria-label="SSH 公钥"
          value={text}
          onChange={(e) => setText(e.target.value)}
          rows={6}
          spellCheck={false}
          className="mono text-xs"
          placeholder="ssh-ed25519 AAAA… laptop（每行一个）"
        />
      )}
      {editable && (
        <div className="flex items-center gap-3">
          <Button variant="primary" onClick={save}>
            保存公钥
          </Button>
          {msg && <span className={`text-xs ${msg.ok ? "text-run" : "text-fail"}`}>{msg.text}</span>}
        </div>
      )}
    </div>
  );
}

function Password() {
  const [oldPw, setOld] = useState("");
  const [newPw, setNew] = useState("");
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const submit = async () => {
    setMsg(null);
    try {
      await changePassword(oldPw, newPw);
      setOld("");
      setNew("");
      setMsg({ ok: true, text: "密码已修改" });
    } catch (e) {
      setMsg({ ok: false, text: e instanceof ApiFailure ? e.body.message : String(e) });
    }
  };
  return (
    <div className="max-w-sm space-y-3 p-3">
      <Field label="当前密码">
        <Input type="password" value={oldPw} onChange={(e) => setOld(e.target.value)} autoComplete="current-password" />
      </Field>
      <Field label="新密码">
        <Input type="password" value={newPw} onChange={(e) => setNew(e.target.value)} autoComplete="new-password" />
      </Field>
      <div className="flex items-center gap-3">
        <Button variant="primary" onClick={submit} disabled={!oldPw || !newPw}>
          修改密码
        </Button>
        {msg && <span className={`text-xs ${msg.ok ? "text-run" : "text-fail"}`}>{msg.text}</span>}
      </div>
    </div>
  );
}

export function SettingsPage() {
  const me = useMe().data;
  if (!me) return null;
  return (
    <div className="max-w-3xl space-y-4 p-4">
      <Profile me={me} />
      <Panel title="SSH 公钥">
        <Keys editable={me.features.pubkeySelfService} />
      </Panel>
      <Cli me={me} />
      <Panel title="访问令牌">
        <Tokens />
      </Panel>
      <Panel title="镜像仓库凭证">
        <Registries />
      </Panel>
      {/* a password kept elsewhere (a directory's, GitLab's) is not changed here: nothing to show */}
      {me.features.passwordAuth && me.hasPassword && (
        <Panel title="密码">
          <Password />
        </Panel>
      )}
    </div>
  );
}
