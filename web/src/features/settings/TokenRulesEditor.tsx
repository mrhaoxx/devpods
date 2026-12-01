// 令牌的机器与权限: a token's own rules — each a condition written in the
// access rules' language, with completion (the box the admin's rules are
// written in), and what is allowed where it holds — with the machines
// they leave the token shown as they are written.
import { useEffect, useState, type ReactNode } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { previewTokenRules, type TokenMachine, type TokenPreview } from "../../data/api";
import { Button } from "../../design/Button";
import { Input, Notice } from "../../design/Form";
import { ConditionInput, useMachineWords } from "../access/ConditionInput";
import type { Words } from "../access/conditionComplete";
import { emptyDraft, ruleOf, type Draft } from "./tokenRules";

const USE_LABEL = { ok: "可用", view: "只看", no: "不可用" } as const;

/** the machines the rules leave the token, cluster by cluster */
function MachineMap({ preview }: { preview: TokenPreview }) {
  const all = preview.clusters.flatMap((c) => c.machines);
  const count = (u: TokenMachine["use"]) => all.filter((m) => m.use === u).length;
  return (
    <div className="space-y-1.5 rounded-md border border-line p-2" aria-label="令牌可用的机器">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
        <span className="font-medium text-ink">
          这个令牌能用 <span className="mono">{count("ok")}</span> 台机器
        </span>
        <span className="text-[11px] text-muted">
          只看 <span className="mono">{count("view")}</span> · 不可用 <span className="mono">{count("no")}</span> · 你本人能用的共 <span className="mono">{all.length}</span> 台
        </span>
      </div>
      {preview.clusters.map((c) => (
        <div key={c.name} className="space-y-1">
          {(c.name || c.partitions.length > 0) && (
            <div className="text-[11px] text-muted">
              {c.name && <span className="mono text-ink">{c.name}</span>}
              {c.partitions.length > 0 && <span> 分区 {c.partitions.join("、")}</span>}
            </div>
          )}
          <div className="relative flex max-h-40 flex-wrap gap-1 overflow-auto">
            {c.machines.map((m) => (
              <span
                key={m.name}
                aria-label={`${m.name} ${USE_LABEL[m.use]}`}
                title={`${m.name}${m.gpuTotal ? ` · ${m.gpuTotal} 卡${m.gpuModel ? ` ${m.gpuModel}` : ""}` : ""} · ${USE_LABEL[m.use]}${m.rule >= 0 && preview.rules.length > 1 ? `（规则 ${m.rule + 1}）` : ""}`}
                className={`mono inline-flex h-6 items-center gap-1 rounded border px-1.5 text-[11px] whitespace-nowrap ${
                  m.use === "ok" ? "border-accent bg-accent-soft text-accent" : m.use === "view" ? "border-line text-muted" : "border-dashed border-line text-faint opacity-60"
                }`}
              >
                {m.name}
                {m.gpuTotal > 0 && <span className="opacity-70">{m.gpuTotal}卡</span>}
                {m.use === "view" && <span className="font-sans">只看</span>}
              </span>
            ))}
            {c.machines.length === 0 && <span className="text-[11px] text-faint">没有你能用的机器</span>}
          </div>
        </div>
      ))}
    </div>
  );
}

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid grid-cols-[3rem_minmax(0,1fr)] items-start gap-2">
      <span className="pt-1 text-[11px] text-muted">{label}</span>
      <div className="flex min-w-0 flex-wrap items-center gap-1">{children}</div>
    </div>
  );
}

function RuleCard({ n, d, set, onRemove, words, problem }: { n: number; d: Draft; set: (d: Draft) => void; onRemove?: () => void; words: Words; problem?: string }) {
  return (
    <section aria-label={`规则 ${n}`} className="space-y-2 rounded-md border border-line p-2">
      <div className="flex items-center gap-2">
        <span className="font-medium text-ink">规则 {n}</span>
        {onRemove && (
          <button type="button" className="ml-auto text-muted hover:text-fail" aria-label={`删除规则 ${n}`} onClick={onRemove}>
            ✕
          </button>
        )}
      </div>
      <Row label="在哪里">
        <div className="min-w-0 flex-1">
          <ConditionInput
            label={`规则 ${n} 的条件`}
            value={d.match}
            onChange={(v) => set({ ...d, match: v })}
            words={words}
            fields={["partition", "cluster", "machine"]}
            rows={1}
            placeholder="留空 = 所有机器；例：partition = gpu and machine != st5"
          />
        </div>
      </Row>
      {problem && <Notice>{problem}</Notice>}
      <Row label="可以">
        <label className="inline-flex items-center gap-1.5">
          <input type="radio" name={`use-${n}`} checked={d.use === "use"} onChange={() => set({ ...d, use: "use" })} />
          使用
        </label>
        <label className="inline-flex items-center gap-1.5" title="能看到这些机器和上面的占用，不能在上面运行或预约">
          <input type="radio" name={`use-${n}`} checked={d.use === "view"} onChange={() => set({ ...d, use: "view" })} />
          只看
        </label>
      </Row>
      {d.use === "use" && (
        <>
          <Row label="允许">
            <label className="inline-flex items-center gap-1.5" title="关掉后，用它建的 DevPod 和任务必须写 spec.home: none，装进去的东西不会落到你的家目录">
              <input type="checkbox" checked={d.home} onChange={(e) => set({ ...d, home: e.target.checked })} />
              挂载家目录
            </label>
            {(
              [
                ["privileged", "特权容器"],
                ["hostNetwork", "主机网络"],
                ["hostPID", "主机 PID"],
                ["hostIPC", "主机 IPC"],
              ] as const
            ).map(([k, label]) => (
              <label key={k} className="inline-flex items-center gap-1.5 pl-2">
                <input type="checkbox" checked={d[k]} onChange={(e) => set({ ...d, [k]: e.target.checked })} />
                {label}
              </label>
            ))}
          </Row>
          <Row label="">
            <span className="w-64">
              <Input
                aria-label={`规则 ${n} 可加的 capability`}
                className="mono h-6"
                placeholder="可加的 capability，如 NET_ADMIN"
                disabled={d.privileged}
                value={d.caps}
                onChange={(e) => set({ ...d, caps: e.target.value })}
              />
            </span>
            <Button onClick={() => set({ ...d, hostPaths: [...d.hostPaths, { path: "", writable: false }] })}>添加主机路径</Button>
          </Row>
          {d.hostPaths.map((h, i) => (
            <Row key={i} label={i === 0 ? "主机路径" : ""}>
              <Input
                aria-label={`规则 ${n} 的主机路径 ${i + 1}`}
                className="mono h-6 min-w-0 flex-1"
                placeholder="/data/models"
                value={h.path}
                onChange={(e) => set({ ...d, hostPaths: d.hostPaths.map((x, j) => (j === i ? { ...x, path: e.target.value } : x)) })}
              />
              <label className="inline-flex items-center gap-1">
                <input type="checkbox" checked={h.writable} onChange={(e) => set({ ...d, hostPaths: d.hostPaths.map((x, j) => (j === i ? { ...x, writable: e.target.checked } : x)) })} />
                可写
              </label>
              <button type="button" className="text-muted hover:text-fail" aria-label={`删除主机路径 ${i + 1}`} onClick={() => set({ ...d, hostPaths: d.hostPaths.filter((_, j) => j !== i) })}>
                ✕
              </button>
            </Row>
          ))}
          {!d.home && <p className="pl-14 text-[11px] text-muted">不挂家目录：用这个令牌建的 DevPod 和任务要写 <code className="mono">spec.home: none</code>。</p>}
        </>
      )}
    </section>
  );
}

/**
 * The editor: value null = the token is not narrowed (it may do what its
 * owner may); else the rules, first match first — a machine none holds
 * for is not the token's to use.
 */
export function TokenRulesEditor({ value, onChange }: { value: Draft[] | null; onChange: (v: Draft[] | null) => void }) {
  const words = useMachineWords(value !== null); // what there is to name: the machines the caller may use themselves
  const rules = (value ?? []).map(ruleOf);
  const key = JSON.stringify(rules);
  // asked once the picking pauses: every pick would ask the server
  const [asked, setAsked] = useState(key);
  useEffect(() => {
    const t = setTimeout(() => setAsked(key), 250);
    return () => clearTimeout(t);
  }, [key]);
  const preview = useQuery({
    queryKey: ["token-preview", asked],
    queryFn: () => previewTokenRules(JSON.parse(asked) as ReturnType<typeof ruleOf>[]),
    enabled: value !== null,
    placeholderData: keepPreviousData,
  });
  const set = (i: number, d: Draft) => onChange((value ?? []).map((x, j) => (j === i ? d : x)));
  return (
    <fieldset className="space-y-2">
      <legend className="text-xs font-medium">机器与权限</legend>
      <div className="flex flex-wrap gap-x-4 gap-y-1">
        <label className="inline-flex items-center gap-1.5">
          <input type="radio" name="token-range" checked={value === null} onChange={() => onChange(null)} />
          不限制
        </label>
        <label className="inline-flex items-center gap-1.5">
          <input type="radio" name="token-range" checked={value !== null} onChange={() => value === null && onChange([emptyDraft()])} />
          限制
        </label>
      </div>
      {value !== null && (
        <div className="space-y-2">
          <p className="text-[11px] text-muted">{value.length > 1 ? "第一条符合的规则生效；" : ""}没有规则符合的机器不可用。规则不会超出你本人的权限。</p>
          {value.map((d, i) => (
            <RuleCard
              key={i}
              n={i + 1}
              d={d}
              set={(x) => set(i, x)}
              onRemove={value.length > 1 ? () => onChange(value.filter((_, j) => j !== i)) : undefined}
              words={words}
              problem={preview.data?.problems.find((p) => p.rule === i)?.message}
            />
          ))}
          <Button onClick={() => onChange([...value, emptyDraft()])}>再加一条规则</Button>
          {preview.data && <MachineMap preview={preview.data} />}
          {preview.isError && <Notice>{preview.error instanceof Error ? preview.error.message : String(preview.error)}</Notice>}
        </div>
      )}
    </fieldset>
  );
}
