// The reservation form (节点预约): a new reservation of one or more
// machines, a move of one that has not started, or a new end of one that
// has. A reservation mode's own bookings (credit's) take the same form with
// what the mode adds (ReserveVariant).
import { keyOf, refOfKey } from "../../../data/cluster";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ApiFailure, createReservation, patchReservation, type NodeChoice, type Reservation, type ReservationRules } from "../../../data/api";
import { Button } from "../../../design/Button";
import { Field, Input, Notice, Select } from "../../../design/Form";
import {
  type Amount,
  amountOf,
  capOf,
  cpuShare,
  freeIn,
  presets,
  fmtClock,
  fmtDay,
  fmtSpan,
  fromInput,
  periodError,
  slotStart,
  toInput,
} from "../../../lib/reservations";
import * as Dialog from "@radix-ui/react-dialog";

/** What the form says, for a mode's part of it. */
export type VariantForm = {
  edit?: Reservation;
  /** the period asked for ("" for a time not filled in) */
  period: { node: string; start: string; end: string };
  /** what is wrong with the period, by the console's rules */
  problem: string | null;
  purpose: string;
  setPurpose: (v: string) => void;
  /** the (first) machine asked for */
  first?: NodeChoice;
  /** something was changed: the error and outcome said go */
  touch: () => void;
};

/** A mode's part of the form. */
export type VariantPart = {
  /** in place of the amount (the console's: cards and cores) */
  amount: ReactNode;
  /** in place of the purpose */
  purpose: ReactNode;
  /** after the rules (a quote) */
  summary?: ReactNode;
  /** whether it may be saved */
  ready: boolean;
  /** saves an edit — times: those changed */
  saveEdit: (edit: Reservation, times: { start?: string; end?: string }) => Promise<void>;
  /** a save failed */
  onError?: () => void;
};

/** ReserveVariant: what a reservation mode adds to the form for its own
 *  bookings. The console's own reservations (basic) pass none. */
export type ReserveVariant = {
  /** the steps its times fall on (else the rules') */
  granularitySeconds?: number;
  /** false: the rules' longest and farthest ahead do not apply (the mode decides them) */
  limits?: boolean;
  /** a wider form */
  wide?: boolean;
  /** its part of the form — a hook, called on every render */
  use: (form: VariantForm) => VariantPart;
};

const noPart = (): VariantPart | undefined => undefined;

/** apiMessage turns a reservation API failure into a sentence. */
export function apiMessage(e: unknown, whole = false): string {
  if (e instanceof ApiFailure) {
    if (e.code === "NOT_RESERVABLE") return "这台机器没有开放预约。";
    if (e.code === "ACL_DENIED") return "你没有使用这台机器的权限。";
    if (e.code === "WHOLE_MACHINES") return "这个集群只能预约整台机器；要按卡/核预约，请管理员在集群设置里打开「按卡/核预约」。";
    return e.body.message;
  }
  return String(e);
}

/** num: a count of cores as said — at most one decimal. */
export const num = (n: number) => String(Math.round(n * 10) / 10);

/** Ask: what of a machine a reservation asks for — cards and cores; neither: all of it. */
type Ask = { gpu?: number; cpu?: number };
const wholeAsk = (a: Ask) => a.gpu == null && a.cpu == null;

/** node: the node's key, <cluster>/<name> in a console of several clusters */
export type Draft = { node: string; start: number; end: number; edit?: Reservation; nodes?: string[] };
export const nodeKey = (b: Reservation) => keyOf({ cluster: b.cluster, name: b.node });

/** The form: new reservation, move (not started) or move the end of one that has started. */
export function ReserveDialog({
  draft,
  nodes,
  blocks,
  rules,
  now,
  forOthers,
  partialIn,
  onClose,
  variant,
}: {
  draft: Draft;
  nodes: NodeChoice[];
  /** whether a cluster's reservations may be of part of a machine; else whole machines */
  partialIn: (cluster?: string) => boolean;
  /** the reservations on the timeline: what the form says is free from */
  blocks: Reservation[];
  rules: ReservationRules;
  now: number;
  forOthers: boolean;
  onClose: () => void;
  /** a reservation mode's own bookings (credit's): what it adds to the form */
  variant?: ReserveVariant;
}) {
  const qc = useQueryClient();
  const edit = draft.edit;
  const active = edit?.phase === "Active";
  const [node, setNode] = useState(draft.node);
  const ref = refOfKey(node);
  const several = nodes.some((n) => n.cluster);
  // a new one may be for several machines at once: one reservation each
  const [picked, setPicked] = useState<string[]>(draft.nodes ?? [draft.node]);
  // amounts only while every machine asked for is of a cluster that allows parts
  const partial = (edit ? [node] : picked).every((k) => partialIn(refOfKey(k).cluster));
  const [outcome, setOutcome] = useState<{ made: number; failed: { key: string; why: string }[] } | null>(null);
  const nameOf = (key: string) => {
    const r = refOfKey(key);
    return several && r.cluster ? `${r.cluster} · ${r.name}` : r.name;
  };
  const [error, setError] = useState<string | null>(null);
  const [purpose, setPurpose] = useState(edit?.purpose ?? "");
  const [forUser, setForUser] = useState("");
  const g = (variant?.granularitySeconds ?? rules.granularitySeconds) * 1000;
  // the rules' longest and farthest ahead, unless the mode decides them
  const limits = variant?.limits === false ? { ...rules, granularitySeconds: g / 1000, maxAdvanceSeconds: 0, maxDurationSeconds: 0 } : rules;
  // the system's own pickers (no step: Safari's handles it badly); what
  // is typed is rounded out to whole steps, and the period said below
  const [start, setStart] = useState(toInput(draft.start));
  const [end, setEnd] = useState(toInput(draft.end));
  const s = active ? Date.parse(edit!.start) : slotStart(fromInput(start), g);
  const rawEnd = fromInput(end);
  const e = Number.isNaN(rawEnd) ? NaN : slotStart(rawEnd + g - 1, g);
  const problem = active
    ? Number.isNaN(e)
      ? "请填写结束时间"
      : e <= now
        ? "结束时间要在现在之后（要立刻结束请提前释放）"
        : limits.maxDurationSeconds > 0 && e - Date.parse(edit!.start) > limits.maxDurationSeconds * 1000
          ? `单次最长 ${fmtSpan(limits.maxDurationSeconds * 1000)}`
          : null
    : periodError(s, e, limits, now);
  // a time not filled in is no time (not an error to throw)
  const iso = (t: number) => (Number.isFinite(t) ? new Date(t).toISOString() : "");
  const period = { node: ref.name, start: iso(s), end: iso(e) };
  // how much of the machine: the whole of it when that time is free, else
  // the most offered that fits (an edit: what it holds)
  const blocksOf = (k: string) => blocks.filter((b) => nodeKey(b) === k);
  const nodeOf = (k: string) => nodes.find((n) => keyOf(n) === k);
  const first = nodeOf(edit ? node : (picked[0] ?? draft.node)) ?? nodeOf(draft.node);
  const cap: Amount = first ? capOf(first) : { gpu: 0, cpu: 0 };
  const offered = presets(cap);
  const [ask, setAsk] = useState<Ask>(() => {
    if (edit) return { gpu: edit.gpu, cpu: edit.cpu };
    if (!partial) return {}; // the whole machine
    const k = draft.nodes?.[0] ?? draft.node;
    const n = nodeOf(k);
    if (!n) return {};
    const c = capOf(n);
    const free = freeIn(blocksOf(k), Math.max(draft.start, now), draft.end, c);
    const p = presets(c).find((p) => (wholeAsk(p) ? free.gpu === c.gpu && free.cpu === c.cpu : (p.gpu ?? 0) <= free.gpu && (p.cpu ?? 0) <= free.cpu));
    return p ? { gpu: p.gpu, cpu: p.cpu } : {};
  });
  // an edit whose cores are not its cards' share: they were set by hand
  const [ownCpu, setOwnCpu] = useState(() => !!edit && cap.gpu > 0 && edit.gpu != null && edit.cpu != null && edit.cpu !== cpuShare(edit.gpu, cap));
  // what is typed as another amount (empty while a preset is chosen)
  const [custom, setCustom] = useState(() =>
    edit && !wholeAsk(ask) && !presets(cap).some((p) => (cap.gpu > 0 ? p.gpu === edit.gpu : p.cpu === edit.cpu)) ? String((cap.gpu > 0 ? edit.gpu : edit.cpu) ?? "") : "",
  );
  const pick = (a: Ask) => (setAsk(a), touch());
  // a machine of a cluster of whole machines picked: the whole machine
  useEffect(() => {
    if (!partial && !edit) setAsk({});
  }, [partial, edit]);
  // another machine of another size first: the amount starts over
  const capKey = `${cap.gpu}/${cap.cpu}`;
  const lastCap = useRef(capKey);
  useEffect(() => {
    if (lastCap.current === capKey) return;
    lastCap.current = capKey;
    setAsk({});
    setCustom("");
    setOwnCpu(false);
  }, [capKey]);
  // what the ask is on a machine of c: cards take that machine's share of
  // the cores (unless the cores were set by hand)
  const askOn = (c: Amount): Amount =>
    wholeAsk(ask) ? c : c.gpu > 0 && ask.gpu != null && !ownCpu ? { gpu: ask.gpu, cpu: cpuShare(ask.gpu, c) } : { gpu: ask.gpu ?? 0, cpu: ask.cpu ?? 0 };
  // the times to check, as the console does: from now; a change only for
  // the time it adds — all it has left when it asks for more (one made
  // before shares may overlap another and still be shortened or renamed)
  const spansOf = (c: Amount): [number, number][] => {
    const from = Math.max(s, now);
    if (!edit) return [[from, e]];
    const was = amountOf(edit, c);
    const want = askOn(c);
    if (want.gpu > was.gpu || want.cpu > was.cpu || (wholeAsk(ask) && !wholeAsk(edit))) return [[from, e]];
    const [os, oe] = [Date.parse(edit.start), Date.parse(edit.end)];
    const out: [number, number][] = [];
    if (from < os) out.push([from, Math.min(os, e)]);
    if (e > oe) out.push([Math.max(oe, from), e]);
    return out.filter(([a, b]) => a < b);
  };
  // what is free on each machine in that time, beside the others (not the
  // one being changed) — to say whether this one will overlap them: it may
  // the mode's part of the form (a hook: the same on every render)
  const part = (variant?.use ?? noPart)({ edit, period, problem, purpose, setPurpose, first, touch });
  const rooms = part || Number.isNaN(e) || problem
    ? []
    : (edit ? [node] : picked).flatMap((k) => {
        const n = nodeOf(k);
        if (!n) return [];
        const c = capOf(n);
        const spans = spansOf(c);
        if (spans.length === 0) return []; // nothing more asked
        const frees = spans.map(([a, b]) => freeIn(blocksOf(k), a, b, c, edit?.id));
        const free = { gpu: Math.min(...frees.map((f) => f.gpu)), cpu: Math.min(...frees.map((f) => f.cpu)) };
        const want = askOn(c);
        const ok = frees.every((f) => (wholeAsk(ask) ? f.gpu === c.gpu && f.cpu === c.cpu : want.gpu <= f.gpu && want.cpu <= f.cpu));
        const what = c.gpu > 0 ? `${free.gpu} 卡 · ${num(free.cpu)} 核` : `${num(free.cpu)} 核`;
        return [{ k, ok, what, full: free.gpu <= 0 && free.cpu <= 0 }];
      });
  const noticeMs = rules.clearNoticeSeconds * 1000;
  const done = () => {
    void qc.invalidateQueries({ queryKey: ["reservations"] });
    void qc.invalidateQueries({ queryKey: ["node-choices"] });
    onClose();
  };
  function touch() {
    setError(null);
    setOutcome(null);
  }
  const save = useMutation({
    mutationFn: async () => {
      if (edit && part) {
        await part.saveEdit(edit, {
          ...(!active && s !== Date.parse(edit.start) ? { start: period.start } : {}),
          ...(e !== Date.parse(edit.end) ? { end: period.end } : {}),
        });
        return { made: 1, failed: [] };
      }
      if (edit) {
        // only what was changed
        const body: { start?: string; end?: string; purpose?: string; gpu?: number; cpu?: number; whole?: boolean } = {};
        if (!active && s !== Date.parse(edit.start)) body.start = period.start;
        if (e !== Date.parse(edit.end)) body.end = period.end;
        if (purpose.trim() !== (edit.purpose ?? "")) body.purpose = purpose.trim();
        if ((ask.gpu ?? null) !== (edit.gpu ?? null) || (ask.cpu ?? null) !== (edit.cpu ?? null)) {
          if (wholeAsk(ask)) body.whole = true;
          else Object.assign(body, { gpu: ask.gpu ?? 0, ...(ask.cpu != null ? { cpu: ask.cpu } : {}) });
        }
        if (Object.keys(body).length > 0) await patchReservation(edit, body);
        return { made: 1, failed: [] };
      }
      const keys = picked;
      const extra = {
        ...(purpose.trim() ? { purpose: purpose.trim() } : {}),
        ...(forOthers && forUser.trim() ? { user: forUser.trim() } : {}),
        // cards alone: the console gives each machine its share of the cores
        ...(ask.gpu != null ? { gpu: ask.gpu } : {}),
        ...(ask.cpu != null && (ownCpu || ask.gpu == null) ? { cpu: ask.cpu } : {}),
      };
      const results = await Promise.allSettled(keys.map((k) => createReservation(refOfKey(k).cluster, { ...period, ...extra, node: refOfKey(k).name })));
      const failed = results.flatMap((r, i) => (r.status === "rejected" ? [{ key: keys[i], why: apiMessage(r.reason, !partial) }] : []));
      return { made: keys.length - failed.length, failed };
    },
    onSuccess: (r) => {
      if (r.failed.length === 0) return done();
      // those made are made; the rest stay picked, to try again
      void qc.invalidateQueries({ queryKey: ["reservations"] });
      setOutcome(r);
      setPicked(r.failed.map((f) => f.key));
    },
    onError: (err) => {
      setError(apiMessage(err, !partial));
      part?.onError?.();
    },
  });
  return (
    <Dialog.Root open onOpenChange={(o) => !o && onClose()}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-40 bg-black/30" />
        <Dialog.Content aria-describedby={undefined} className={`fixed left-1/2 top-4 z-50 max-h-[calc(100dvh-2rem)] ${variant?.wide ? "w-[min(92vw,520px)]" : "w-[min(92vw,440px)]"} -translate-x-1/2 space-y-3 overflow-y-auto rounded-lg border border-line bg-surface p-4 shadow-xl sm:top-[10vh] sm:max-h-[80vh]`}>
          <Dialog.Title className="text-sm font-semibold">{edit ? "修改预约" : "预约节点"}</Dialog.Title>
          <form
            className="space-y-3"
            onSubmit={(ev) => {
              ev.preventDefault();
              if (problem) return;
              if (part && (!part.ready || save.isPending)) return;
              save.mutate();
            }}
          >
            {edit ? (
              <Field label="节点">
                <Select aria-label="节点" value={node} disabled onChange={(ev) => (setNode(ev.target.value), touch())}>
                  {nodes.map((n) => (
                    <option key={keyOf(n)} value={keyOf(n)}>
                      {several && n.cluster ? `${n.cluster} · ` : ""}
                      {n.name}
                      {n.gpuTotal > 0 ? ` · ${n.gpuModel ?? "GPU"} ×${n.gpuTotal}` : ""}
                    </option>
                  ))}
                </Select>
              </Field>
            ) : (
              <fieldset className="space-y-1">
                <legend className="mb-1 flex w-full items-center justify-between text-xs font-medium">
                  <span>节点（可多选，已选 {picked.length} 台）</span>
                  <span className="flex gap-2 font-normal">
                    <button type="button" className="text-accent hover:underline" onClick={() => (setPicked(nodes.map(keyOf)), touch())}>
                      全选
                    </button>
                    <button type="button" className="text-accent hover:underline" onClick={() => (setPicked([]), touch())}>
                      清空
                    </button>
                  </span>
                </legend>
                <div className="relative max-h-48 space-y-0.5 overflow-auto rounded-md border border-line p-1.5">
                  {nodes.map((n) => {
                    const k = keyOf(n);
                    return (
                      <label key={k} className="flex items-center gap-2 rounded px-1 py-0.5 text-xs hover:bg-sunk">
                        <input
                          type="checkbox"
                          aria-label={nameOf(k)}
                          checked={picked.includes(k)}
                          onChange={(ev) => (setPicked((cur) => (ev.target.checked ? [...cur, k] : cur.filter((x) => x !== k))), touch())}
                        />
                        <span className="mono break-all">{nameOf(k)}</span>
                        {n.gpuTotal > 0 && <span className="text-muted">{`${n.gpuModel ?? "GPU"} ×${n.gpuTotal}`}</span>}
                      </label>
                    );
                  })}
                </div>
              </fieldset>
            )}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="开始">
                <Input aria-label="开始" type="datetime-local" value={start} disabled={active} onChange={(ev) => (setStart(ev.target.value), touch())} />
              </Field>
              <Field label="结束">
                <Input aria-label="结束" type="datetime-local" value={end} onChange={(ev) => (setEnd(ev.target.value), touch())} />
              </Field>
            </div>
            {part ? (
              part.amount
            ) : (
            <div className="space-y-1">
              <div className="text-xs font-medium">
                {partial
                  ? "要多少"
                  : edit && (edit.gpu != null || edit.cpu != null)
                    ? `这份预约：${cap.gpu > 0 ? `${edit.gpu ?? 0} 卡 · ` : ""}${num(edit.cpu ?? 0)} 核（按卡/核预约关闭前约的，保留到结束）`
                    : "整台机器（预约期间只归你）"}
              </div>
              {partial && (
              <div role="radiogroup" aria-label="要多少" className="flex flex-wrap items-center gap-1.5 text-xs">
                {offered.map((p) => {
                  const on = (p.gpu ?? null) === (ask.gpu ?? null) && (p.gpu != null || (p.cpu ?? null) === (ask.cpu ?? null));
                  return (
                    <button
                      key={p.label}
                      type="button"
                      role="radio"
                      aria-checked={on}
                      onClick={() => (setOwnCpu(false), setCustom(""), pick({ gpu: p.gpu, cpu: p.cpu }))}
                      className={`rounded border px-2 py-0.5 ${on ? "border-accent bg-accent-soft text-accent" : "border-line hover:bg-sunk"}`}
                    >
                      {p.label}
                    </button>
                  );
                })}
                <Input
                  aria-label={cap.gpu > 0 ? "自定义卡数" : "自定义核数"}
                  type="number"
                  min={1}
                  max={cap.gpu > 0 ? cap.gpu : cap.cpu || undefined}
                  placeholder={cap.gpu > 0 ? "其他卡数" : "其他核数"}
                  className="!w-24"
                  value={custom}
                  onChange={(ev) => {
                    setCustom(ev.target.value);
                    const n = Number(ev.target.value);
                    if (!Number.isInteger(n) || n < 1) return;
                    pick(cap.gpu > 0 ? { gpu: n, cpu: ownCpu && ask.cpu != null ? ask.cpu : cpuShare(n, cap) } : { cpu: n });
                  }}
                />
                {cap.gpu > 0 && !wholeAsk(ask) && (
                  <>
                    {ownCpu ? (
                      <Input
                        aria-label="CPU 核数"
                        type="number"
                        min={1}
                        className="!w-20"
                        value={String(ask.cpu ?? "")}
                        onChange={(ev) => {
                          const n = Number(ev.target.value);
                          if (n > 0) pick({ gpu: ask.gpu, cpu: n });
                        }}
                      />
                    ) : (
                      <span className="text-muted">{!edit && picked.length > 1 ? "→ 每台按卡数配 CPU" : `→ ${ask.cpu} 核`}</span>
                    )}
                    <button type="button" className="text-accent hover:underline" onClick={() => setOwnCpu((o) => !o)}>
                      {ownCpu ? "按卡数配 CPU" : "调整 CPU"}
                    </button>
                  </>
                )}
              </div>
              )}
              {/* reservations may overlap past what a machine has: said, not refused */}
              {rooms.map((r) => (
                <p key={r.k} className={`text-[11px] ${r.ok ? "text-run" : "text-warm"}`}>
                  {r.ok
                    ? partial
                      ? `✓ 这段时间 ${nameOf(r.k)} 还能约 ${r.what}`
                      : `✓ 这段时间 ${nameOf(r.k)} 空着`
                    : `⚠ ${nameOf(r.k)} 这段时间已有预约，会与之重叠：届时与对方共用这台机器${partial && !r.full ? `（不重叠最多还能约 ${r.what}）` : ""}`}
                </p>
              ))}
            </div>
            )}
            {part ? (
              part.purpose
            ) : (
              <Field label="用途（选填）">
                <Input aria-label="用途" value={purpose} maxLength={200} placeholder="例如：跑 sglang 基准" onChange={(ev) => (setPurpose(ev.target.value), touch())} />
              </Field>
            )}
            {forOthers && !edit && (
              <Field label="为谁预约" hint="留空为自己；对方要能使用这台机器">
                <Input aria-label="为谁预约" className="mono" value={forUser} placeholder="用户名" onChange={(ev) => (setForUser(ev.target.value), touch())} />
              </Field>
            )}
            {!problem && (
              <p className="text-xs">
                实际预约：{fmtDay(s)} {fmtClock(s)} – {fmtDay(e)} {fmtClock(e)}，{fmtSpan(e - s)}
              </p>
            )}
            <p className="text-[11px] text-muted">
              北京时间，{fmtSpan(g)}一档，不在整档上的时间自动取整
              {limits.maxDurationSeconds > 0 && `，单次最长 ${fmtSpan(limits.maxDurationSeconds * 1000)}`}
              {limits.maxAdvanceSeconds > 0 && `，最多提前 ${fmtSpan(limits.maxAdvanceSeconds * 1000)}`}。
            </p>
            {part?.summary}
            {problem && <Notice>{problem}</Notice>}
            {error && <Notice>{error}</Notice>}
            {outcome && (
              <Notice tone="warm">
                {outcome.made} 台已预约；以下没有成功，仍勾选着，可以改了再试：
                {outcome.failed.map((f) => (
                  <span key={f.key} className="block">
                    {nameOf(f.key)}：{f.why}
                  </span>
                ))}
              </Notice>
            )}
            {!edit && !problem && noticeMs > 0 && s < now + noticeMs && (
              <p className="text-[11px] text-warm">
                {partial ? "如果机器上有人在用没被预约的部分" : "如果机器上有人在用"}，他们会先收到通知，最晚 {fmtClock(now + noticeMs)} 前腾出。
              </p>
            )}
            {!edit && (
              <p className="text-[11px] text-muted">
                {partial
                  ? "约到的卡和核在预约期间只归你，机器上没被约走的部分别人照样可以用。开始时如果有人占着你约的部分，他们会先收到通知、到时被休眠。到期后，你在这台机器上只靠这份预约运行的 DevPod 会被自动休眠。"
                  : "预约期间整台机器只归你。开始时如果有人在用这台机器，他们会先收到通知、到时被休眠。到期后，你在这台机器上只靠这份预约运行的 DevPod 会被自动休眠。"}
              </p>
            )}
            <div className="flex justify-end gap-2">
              <Dialog.Close asChild>
                <Button type="button">取消</Button>
              </Dialog.Close>
              <Button type="submit" variant="primary" disabled={!!problem || save.isPending || (!edit && picked.length === 0) || (!!part && !part.ready)}>
                {edit ? "保存" : picked.length > 1 ? `预约 ${picked.length} 台` : "预约"}
              </Button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

