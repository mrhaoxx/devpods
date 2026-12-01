// 访问令牌 (设置): personal access tokens for the REST API. A token acts
// as its owner within the scopes picked here and, optionally, only on
// the DevPods named; the token itself is shown once.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { createToken, deleteToken, listTokens, patchToken, tokenRecord, type TokenEvent, type TokenScope, type TokenView } from "../../data/api";
import { useDevPods } from "../../data/queries";
import { useClusterList } from "../../data/clusterFilter";
import { Badge } from "../../design/Badge";
import { Button } from "../../design/Button";
import { ConfirmDialog } from "../../design/ConfirmDialog";
import { CopyBlock } from "../../design/Copy";
import { Drawer } from "../../design/Drawer";
import { Field, Input, Notice, Select } from "../../design/Form";
import { fmtTime } from "../../lib/reservations";
import { TokenRulesEditor } from "./TokenRulesEditor";
import { allowedText, draftOf, ruleOf, type Draft } from "./tokenRules";

/** the scopes a token with rules cannot carry: each would hand it its owner's whole account, past its rules */
const beyondRules = (id: string) => id.startsWith("admin:") || id === "keys:write";

const EXPIRY = [
  [7, "7 天"],
  [30, "30 天"],
  [90, "90 天"],
  [365, "1 年"],
  [0, "永不过期"],
] as const;

function groups(scopes: TokenScope[]): [string, TokenScope[]][] {
  const m = new Map<string, TokenScope[]>();
  for (const s of scopes) m.set(s.group, [...(m.get(s.group) ?? []), s]);
  return [...m];
}

function CreateForm({ scopes, onDone }: { scopes: TokenScope[]; onDone: (token: string) => void }) {
  const qc = useQueryClient();
  const mine = useDevPods("mine").data?.items ?? [];
  // a token is limited to DevPods by name: a name in two clusters is one
  // choice, and covers both
  const names = [...new Set(mine.map((d) => d.metadata.name))].sort();
  const where = (n: string) => mine.filter((d) => d.metadata.name === n && d.cluster).map((d) => d.cluster!);
  const [name, setName] = useState("");
  const [picked, setPicked] = useState<Set<string>>(new Set(["devpods:read"]));
  const [limit, setLimit] = useState(false);
  const [devpods, setDevpods] = useState<Set<string>>(new Set());
  const clusterList = useClusterList().data?.items ?? [];
  const [limitClusters, setLimitClusters] = useState(false);
  const [clusters, setClusters] = useState<Set<string>>(new Set());
  const [days, setDays] = useState(30);
  const [rules, setRules] = useState<Draft[] | null>(null);
  const toggle = (set: Set<string>, id: string) => {
    const n = new Set(set);
    if (!n.delete(id)) n.add(id);
    return n;
  };
  const create = useMutation({
    mutationFn: () =>
      createToken({
        name: name.trim(),
        scopes: [...picked].filter((s) => !rules || !beyondRules(s)),
        devpods: limit ? [...devpods] : [],
        expiresInDays: days,
        ...(limitClusters ? { clusters: [...clusters] } : {}),
        ...(rules ? { rules: rules.map(ruleOf) } : {}),
      }),
    onSuccess: (r) => {
      void qc.invalidateQueries({ queryKey: ["tokens"] });
      onDone(r.token);
    },
  });
  const admin = [...picked].some((s) => s.startsWith("admin:"));
  const ok = name.trim() !== "" && picked.size > 0 && (!limit || (devpods.size > 0 && !admin)) && (!limitClusters || clusters.size > 0);
  return (
    <form
      className="space-y-3 rounded-md border border-line p-3"
      onSubmit={(e) => {
        e.preventDefault();
        if (ok) create.mutate();
      }}
    >
      <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_10rem]">
        <Field label="名称" hint="用来辨认这个令牌，例如 ci 或 my-agent">
          <Input aria-label="名称" value={name} onChange={(e) => setName(e.target.value)} maxLength={64} required />
        </Field>
        <Field label="有效期">
          <Select aria-label="有效期" value={days} onChange={(e) => setDays(Number(e.target.value))}>
            {EXPIRY.map(([d, l]) => (
              <option key={d} value={d}>
                {l}
              </option>
            ))}
          </Select>
        </Field>
      </div>
      <fieldset className="space-y-2">
        <legend className="text-xs font-medium">权限</legend>
        <p className="text-[11px] text-muted">只勾选需要的；没勾选的操作一律拒绝。</p>
        <div className="grid gap-x-6 gap-y-2 sm:grid-cols-2">
          {groups(scopes).map(([g, items]) => (
            <div key={g}>
              <div className="mb-0.5 text-[11px] text-faint">{g}</div>
              {items.map((s) => (
                <label key={s.id} className={`flex items-start gap-1.5 py-0.5 text-xs ${rules && beyondRules(s.id) ? "opacity-50" : ""}`} title={rules && beyondRules(s.id) ? "限制了机器与权限的令牌不能带这项权限" : undefined}>
                  <input
                    type="checkbox"
                    className="mt-0.5"
                    disabled={!!rules && beyondRules(s.id)}
                    checked={picked.has(s.id) && !(rules && beyondRules(s.id))}
                    onChange={() => setPicked(toggle(picked, s.id))}
                    aria-label={s.id}
                  />
                  <span>
                    {s.label} <code className="mono text-[11px] text-faint">{s.id}</code>
                  </span>
                </label>
              ))}
            </div>
          ))}
        </div>
      </fieldset>
      <fieldset className="space-y-1">
        <legend className="text-xs font-medium">可操作的 DevPod</legend>
        <label className="flex items-center gap-1.5 text-xs">
          <input type="checkbox" checked={limit} onChange={(e) => setLimit(e.target.checked)} />
          只允许操作指定的 DevPod
        </label>
        {limit && (
          <div className="flex flex-wrap gap-x-4 gap-y-1 pl-5">
            {names.map((n) => (
              <label key={n} className="mono flex items-center gap-1.5 text-xs">
                <input type="checkbox" checked={devpods.has(n)} onChange={() => setDevpods(toggle(devpods, n))} />
                {n}
                {where(n).length > 1 && <span className="font-sans text-[11px] text-faint">（{where(n).join("、")} 都有，都算）</span>}
              </label>
            ))}
            {mine.length === 0 && <span className="text-xs text-faint">你还没有 DevPod</span>}
          </div>
        )}
        {limit && admin && <p className="pl-5 text-[11px] text-fail">限定 DevPod 的令牌不能带管理员权限。</p>}
        {limit && <p className="pl-5 text-[11px] text-muted">限定后，这个令牌不能新建 DevPod，也不能访问审计、公钥等不属于某个 DevPod 的接口。</p>}
        {clusterList.length > 1 && (
          <>
            <label className="flex items-center gap-1.5 text-xs">
              <input type="checkbox" checked={limitClusters} onChange={(e) => setLimitClusters(e.target.checked)} />
              只允许访问指定的集群
            </label>
            {limitClusters && (
              <div className="flex flex-wrap gap-x-4 gap-y-1 pl-5">
                {clusterList.map((c) => (
                  <label key={c.name} className="flex items-center gap-1.5 text-xs">
                    <input type="checkbox" aria-label={`集群 ${c.name}`} checked={clusters.has(c.name)} onChange={() => setClusters(toggle(clusters, c.name))} />
                    {c.displayName || c.name}
                  </label>
                ))}
              </div>
            )}
          </>
        )}
      </fieldset>
      <TokenRulesEditor value={rules} onChange={setRules} />
      {create.isError && <Notice>{create.error instanceof Error ? create.error.message : String(create.error)}</Notice>}
      <div className="flex justify-end">
        <Button type="submit" variant="primary" disabled={!ok || create.isPending}>
          创建令牌
        </Button>
      </div>
    </form>
  );
}

const fmtDay = (iso: string) => new Date(iso).toLocaleString();

/** a token's rules in words, one line each */
function RulesText({ t }: { t: TokenView }) {
  if (!t.rules?.length) return null;
  return (
    <div className="mt-0.5 space-y-0.5 font-sans text-[11px] text-muted">
      {t.rules.map((r, i) => (
        <div key={i}>
          {r.match ? <code className="mono text-ink">{r.match}</code> : <span className="text-ink">所有机器</span>}：{allowedText(r.effect)}
        </div>
      ))}
      <div className="text-faint">其余机器不可用</div>
    </div>
  );
}

/** 令牌范围: a kept token's rules, changed in place — they take effect at once, for what it made too */
function RulesDrawer({ t, onClose }: { t: TokenView; onClose: () => void }) {
  const qc = useQueryClient();
  const [rules, setRules] = useState<Draft[] | null>(t.rules?.length ? t.rules.map(draftOf) : null);
  const blocked = t.scopes.filter(beyondRules);
  const save = useMutation({
    mutationFn: () => patchToken(t.id, { rules: rules ? rules.map(ruleOf) : [] }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["tokens"] });
      onClose();
    },
  });
  return (
    <Drawer
      open
      onOpenChange={(o) => !o && onClose()}
      title={`令牌 ${t.name} 的机器与权限`}
      width={720}
      actions={
        <>
          <Button onClick={onClose}>取消</Button>
          <Button variant="primary" disabled={save.isPending || (!!rules && blocked.length > 0)} onClick={() => save.mutate()}>
            保存
          </Button>
        </>
      }
    >
      <div className="space-y-3 text-xs">
        <p className="text-muted">改动立即生效，对它已经建出来的 DevPod 和任务也一样。</p>
        <TokenRulesEditor value={rules} onChange={setRules} />
        {rules && blocked.length > 0 && (
          <Notice>
            这个令牌带有 <span className="mono">{blocked.join("、")}</span> 权限，不能再加限制：请新建一个不带这些权限的令牌。
          </Notice>
        )}
        {save.isError && <Notice>{save.error instanceof Error ? save.error.message : String(save.error)}</Notice>}
      </div>
    </Drawer>
  );
}

/** 使用记录: what was asked with the token, the latest first — refused or not, and why */
function RecordDrawer({ t, onClose }: { t: TokenView; onClose: () => void }) {
  const [refused, setRefused] = useState(false);
  const [pages, setPages] = useState<{ key: string; items: TokenEvent[]; next: string }>({ key: "", items: [], next: "" });
  const key = `${t.id}/${refused}`;
  const q = useQuery({ queryKey: ["token-record", t.id, refused], queryFn: () => tokenRecord(t.id, refused) });
  const more = useMutation({
    mutationFn: (cursor: string) => tokenRecord(t.id, refused, cursor),
    onSuccess: (r) => setPages((p) => ({ key, items: [...(p.key === key ? p.items : []), ...r.items], next: r.next })),
  });
  const extra = pages.key === key ? pages : { items: [], next: "" };
  const items = [...(q.data?.items ?? []), ...extra.items];
  const next = extra.items.length ? extra.next : (q.data?.next ?? "");
  const WHAT: Record<string, string> = { use: "通过", refused: "拒绝", create: "创建", change: "修改", revoke: "撤销" };
  return (
    <Drawer open onOpenChange={(o) => !o && onClose()} title={`令牌 ${t.name} 的使用记录`} width={760}>
      <div className="space-y-2 text-xs">
        <div className="flex items-center gap-3">
          <label className="inline-flex items-center gap-1.5">
            <input type="checkbox" checked={refused} onChange={(e) => setRefused(e.target.checked)} />
            只看被拒绝的
          </label>
          <span className="text-[11px] text-faint">成功的读取每个接口每分钟记一条；改动和被拒绝的每次都记。保留 90 天。</span>
        </div>
        {q.isError && <Notice>{q.error instanceof Error ? q.error.message : String(q.error)}</Notice>}
        {q.data && items.length === 0 && <p className="py-6 text-center text-faint">{refused ? "没有被拒绝的请求" : "还没有记录"}</p>}
        {items.length > 0 && (
          <table className="w-full border-collapse">
            <thead>
              <tr className="h-6 border-b border-line text-left text-[11px] text-muted">
                <th className="font-normal">时间</th>
                <th className="font-normal">结果</th>
                <th className="font-normal">请求</th>
                <th className="font-normal">原因</th>
                <th className="font-normal">来源</th>
              </tr>
            </thead>
            <tbody>
              {items.map((e, i) => (
                <tr key={i} className="border-b border-line align-top last:border-0">
                  <td className="mono py-1 pr-3 whitespace-nowrap">{fmtTime(e.ts)}</td>
                  <td className="py-1 pr-3 whitespace-nowrap">
                    <Badge tone={e.action === "refused" ? "fail" : e.action === "use" ? "neutral" : "warm"}>{WHAT[e.action] ?? e.action}</Badge>
                  </td>
                  <td className="mono py-1 pr-3 break-all">{e.detail}</td>
                  <td className="mono py-1 pr-3 whitespace-nowrap text-muted">{e.reason}</td>
                  <td className="mono py-1 whitespace-nowrap text-muted">{e.client_ip}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {next && (
          <Button disabled={more.isPending} onClick={() => more.mutate(next)}>
            更早的
          </Button>
        )}
      </div>
    </Drawer>
  );
}

export function Tokens() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["tokens"], queryFn: listTokens });
  const [creating, setCreating] = useState(false);
  const [fresh, setFresh] = useState<string | null>(null);
  const [revoke, setRevoke] = useState<TokenView | null>(null);
  const [ranging, setRanging] = useState<TokenView | null>(null);
  const [record, setRecord] = useState<TokenView | null>(null);
  const del = useMutation({ mutationFn: (id: string) => deleteToken(id), onSuccess: () => void qc.invalidateQueries({ queryKey: ["tokens"] }) });
  if (!q.data) return <p className="p-3 text-xs text-faint">{q.isError ? "加载失败" : "加载中…"}</p>;
  return (
    <div className="space-y-3 p-3 text-xs">
      <p className="text-muted">
        <code className="mono text-ink">Authorization: Bearer dpt_…</code>，接口和所需权限见{" "}
        <a href="/api/openapi.json" target="_blank" rel="noreferrer" className="text-accent hover:underline">
          /api/openapi.json
        </a>
      </p>
      {fresh && (
        <div className="space-y-1.5 rounded-md border border-line bg-accent-soft p-3">
          <p className="font-medium">令牌已创建。它只显示这一次，请现在复制保存。</p>
          <CopyBlock value={fresh} />
          <Button onClick={() => setFresh(null)}>我已保存</Button>
        </div>
      )}
      {q.data.items.length > 0 && (
        <table className="w-full border-collapse">
          <thead>
            <tr className="h-6 border-b border-line text-left text-[11px] text-muted">
              <th className="font-normal">名称</th>
              <th className="font-normal">权限</th>
              <th className="font-normal">范围</th>
              <th className="font-normal">最后使用</th>
              <th className="font-normal">到期</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {q.data.items.map((t) => (
              <tr key={t.id} className="border-b border-line align-top last:border-0">
                <td className="py-1.5 pr-3">
                  <div className="font-medium">{t.name}</div>
                  <div className="mono text-[11px] text-faint">dpt_{t.id}_…</div>
                </td>
                <td className="py-1.5 pr-3">
                  <div className="flex flex-wrap gap-1">
                    {t.scopes.map((s) => (
                      <Badge key={s} tone={s.startsWith("admin:") ? "warm" : "neutral"}>
                        {s}
                      </Badge>
                    ))}
                  </div>
                </td>
                <td className="mono py-1.5 pr-3">
                  {t.devpods.length ? t.devpods.join(", ") : <span className="font-sans text-muted">全部</span>}
                  {!!t.clusters?.length && (
                    <div className="font-sans text-[11px] text-muted">
                      集群：<span className="mono">{t.clusters.join(", ")}</span>
                    </div>
                  )}
                  <RulesText t={t} />
                </td>
                <td className="py-1.5 pr-3 whitespace-nowrap">
                  {t.lastUsed ? <span className="mono">{fmtTime(t.lastUsed)}</span> : <span className="text-faint">从未</span>}
                  {!!t.refused && (
                    <div>
                      <button type="button" onClick={() => setRecord(t)} title="最近 7 天被拒绝的请求">
                        <Badge tone="fail">被拒 {t.refused >= 100 ? "99+" : t.refused}</Badge>
                      </button>
                    </div>
                  )}
                </td>
                <td className="py-1.5 pr-3 whitespace-nowrap">{t.expired ? <Badge tone="fail">已过期</Badge> : t.expiresAt ? fmtDay(t.expiresAt) : "永不"}</td>
                <td className="space-x-3 py-1.5 text-right whitespace-nowrap">
                  <button type="button" onClick={() => setRanging(t)} className="text-muted hover:text-ink" aria-label={`${t.name} 的限制`} title="它建的 DevPod 和任务能用哪些机器、带什么权限">
                    限制
                  </button>
                  <button type="button" onClick={() => setRecord(t)} className="text-muted hover:text-ink" aria-label={`${t.name} 的记录`}>
                    记录
                  </button>
                  <button type="button" onClick={() => setRevoke(t)} className="text-muted hover:text-fail" aria-label={`撤销 ${t.name}`}>
                    撤销
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {creating ? (
        <CreateForm
          scopes={q.data.scopes}
          onDone={(token) => {
            setCreating(false);
            setFresh(token);
          }}
        />
      ) : (
        <Button onClick={() => setCreating(true)}>新建令牌</Button>
      )}
      {ranging && <RulesDrawer key={ranging.id} t={ranging} onClose={() => setRanging(null)} />}
      {record && <RecordDrawer key={record.id} t={record} onClose={() => setRecord(null)} />}
      <ConfirmDialog
        open={!!revoke}
        onOpenChange={(o) => !o && setRevoke(null)}
        title={`撤销令牌 ${revoke?.name ?? ""}？`}
        confirmLabel="撤销"
        danger
        onConfirm={() => {
          if (revoke) del.mutate(revoke.id);
          setRevoke(null);
        }}
      >
        使用这个令牌的脚本会立即失效。{!!revoke?.rules?.length && "它建出来的 DevPod 和任务不再受它的限制，归你本人。"}
      </ConfirmDialog>
    </div>
  );
}
