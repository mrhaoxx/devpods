// What the job lists share (任务, 管理 › 任务): a row for a job or a DevPod
// waiting in line, the columns, and what may be done to rows — with the
// dialogs those actions open.
import { fmtTime } from "../../lib/reservations";
import { useMemo, useRef, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { cancelJob, patchDevPod, patchJob, resubmitJob, setQueuePriority, type Job, type JobPage, type QueuedDevPod } from "../../data/api";
import { ActionMenu } from "../../design/ActionMenu";
import { ConfirmDialog } from "../../design/ConfirmDialog";
import type { RowAction } from "../../design/DataTable";
import { Badge } from "../../design/Badge";
import { Countdown, Elapsed, LimitBar, fmtClockSpan } from "../../design/Clock";
import { fmtHours, jobEnded, sizeText, stateParts } from "./jobs";
import { PriorityDialog } from "./PriorityDialog";

export const failure = (e: unknown) => (e instanceof Error ? e.message : String(e));

/** A DevPod waiting in line, as a row among the jobs (one machine, marked by `devpod`). */
export const devpodRow = (d: QueuedDevPod): Job => ({
  id: d.name ? `DevPod ${d.name}` : "DevPod",
  devpod: d.name ?? "",
  owner: d.owner,
  phase: "Queued",
  reason: d.reason,
  detail: d.detail,
  position: d.position,
  nodes: 1,
  gpus: d.gpus,
  cpus: d.cpus,
  priority: d.priority,
  timeLimitSeconds: 0,
  mine: d.mine,
  canManage: false,
  submitted: d.queuedAt,
  expectedStart: d.expectedStart,
  cluster: d.cluster,
});

export const isDevPod = (j: Job) => j.devpod !== undefined;

/** inLine: jobs under way and DevPods waiting in line as one list, in the line's order —
 *  those running first, then the waiting by place (those with none, held, last). */
export function inLine(items: Job[], devpods: QueuedDevPod[] | undefined): Job[] {
  const rank = (j: Job) => (j.phase === "Running" || j.phase === "Starting" ? 0 : j.position ? 1 : 2);
  return [...items, ...(devpods ?? []).map(devpodRow)]
    .map((j, i) => ({ j, i }))
    .sort((a, b) => rank(a.j) - rank(b.j) || (rank(a.j) === 1 ? (a.j.position ?? 0) - (b.j.position ?? 0) : 0) || a.i - b.i)
    .map((x) => x.j);
}
/** listRows: a paged job list's rows — the first page's under way in the
 * line's order (the DevPods waiting among them), then its ended, then the
 * later pages as they came. */
export function listRows(pages: JobPage[] | undefined): Job[] {
  const first = pages?.[0]?.items ?? [];
  const going = first.filter((j) => !jobEnded(j));
  return [...inLine(going, pages?.[0]?.devpods), ...first.filter(jobEnded), ...(pages?.slice(1).flatMap((p) => p.items) ?? [])];
}

/** intoFirstPage: a paged job list with its first page replaced by `first` (the jobs topic's
 *  answer: what is under way, the counts, the newest ended) and its later pages kept. */
export function intoFirstPage(first: JobPage, old: unknown): { pages: JobPage[]; pageParams: unknown[] } {
  const was = old as { pages?: JobPage[]; pageParams?: unknown[] } | undefined;
  if (!was?.pages?.length) return { pages: [first], pageParams: [""] };
  return { pages: [first, ...was.pages.slice(1)], pageParams: was.pageParams ?? [""] };
}

/** endedIDs: the ended jobs of a page, as one string — a change of it moves the later pages. */
export const endedIDs = (p: JobPage | undefined) => (p?.items ?? []).filter(jobEnded).map((j) => j.id).join(",");

export const rowId = (j: Job) => `${j.cluster ?? ""}/${j.id}`;

/** whereText: the cluster a job runs in (and its machines), or the partition it waits in. */
export function whereText(j: Job): string {
  if (!j.cluster) return j.partition ? `分区 ${j.partition}` : "—";
  const nodes = [...new Set((j.ranks ?? []).map((r) => r.node).filter((n): n is string => !!n))];
  if (jobEnded(j) || nodes.length === 0) return j.cluster;
  return `${j.cluster} · ${nodes.length > 2 ? `${nodes[0]} 等 ${nodes.length} 台` : nodes.join("、")}`;
}

const at = (t: string) => fmtTime(t); // to the second

export type JobColumn = "position" | "job" | "owner" | "state" | "reason" | "time" | "where" | "cluster" | "size" | "priority" | "limit" | "submitted" | "finished" | "actions";

const underWayNow = (j: Job) => j.phase === "Running" || j.phase === "Starting";

/** Lead: what a row is, at its head — a running job's pulsing dot, a waiting one's place in line, how an ended one ended. */
function Lead({ j }: { j: Job }) {
  if (underWayNow(j))
    return <span role="img" aria-label={j.phase === "Starting" ? "启动中" : "运行中"} className={`inline-block size-2 rounded-full ${j.phase === "Starting" ? "run-dot-warm bg-warm" : "run-dot bg-run"}`} />;
  if (jobEnded(j)) {
    const [mark, tone, word] = j.phase === "Succeeded" ? ["✓", "text-run", "已完成"] : j.phase === "Cancelled" ? ["⊘", "text-faint", "已取消"] : ["✕", "text-fail", j.phase === "TimedOut" ? "超时" : "失败"];
    return (
      <span role="img" aria-label={word} className={`font-bold ${tone}`}>
        {mark}
      </span>
    );
  }
  return <span className={`mono tabular-nums ${j.position === 1 && !j.held ? "font-semibold text-accent" : "text-muted"}`}>{j.position ? `#${j.position}` : "—"}</span>;
}

/** whyOf: why a job waits or how it ended, in words (stateParts' detail) — a running job's time is the time column's where there is one. */
const whyOf = (j: Job, now: number, timed: boolean) => (timed && underWayNow(j) ? "" : stateParts(j, now).detail);

/** StateCell: a job's state as a badge; its reason after it only where the table has no column for reasons. */
function StateCell({ j, now, timed, reasons }: { j: Job; now: number; timed: boolean; reasons: boolean }) {
  const s = stateParts(j, now);
  const detail = reasons ? "" : whyOf(j, now, timed);
  return (
    <span className="inline-flex min-w-0 max-w-full items-center gap-1.5">
      <Badge tone={s.tone}>{s.word}</Badge>
      {detail && (
        <span className="min-w-0 truncate text-muted" title={detail}>
          {detail}
        </span>
      )}
    </span>
  );
}

/** ReasonCell: why a job waits, or how it ended — a column of its own. */
function ReasonCell({ j, now, timed }: { j: Job; now: number; timed: boolean }) {
  const why = whyOf(j, now, timed);
  return why ? (
    <span className="block truncate text-muted" title={why}>
      {why}
    </span>
  ) : null;
}

/** TimeCell: a job's time, running — how long it has run with a bar of its limit used; when a waiting one is expected to start, counting down; how long an ended one ran. */
function TimeCell({ j }: { j: Job }) {
  const since = j.attemptAt ?? j.startedAt;
  if (underWayNow(j) && since)
    return (
      <span className="inline-flex items-center gap-2">
        <Elapsed since={since} className="w-[64px] text-right" />
        <LimitBar since={since} limitSeconds={j.timeLimitSeconds} className="!h-1.5 w-16 !rounded-sm" />
      </span>
    );
  if (jobEnded(j)) {
    const ran = since && j.finishedAt ? (Date.parse(j.finishedAt) - Date.parse(since)) / 1000 : undefined;
    return ran !== undefined && ran >= 0 ? <span className="mono inline-block w-[64px] text-right text-muted tabular-nums">{fmtClockSpan(ran)}</span> : null;
  }
  if (j.expectedStart && !j.held)
    return (
      <span className="text-muted">
        <Countdown until={j.expectedStart} done="0:00" className="inline-block w-[64px] text-right text-ink" /> 后开始
      </span>
    );
  return null;
}

/** useJobTable: the columns asked for, what may be done to rows (readOnly: nothing), and the dialogs to render. */
export function useJobTable(opts: { columns: JobColumn[]; now: number; readOnly?: boolean; onError(msg: string): void }) {
  const qc = useQueryClient();
  const [prioritizing, setPrioritizing] = useState<{ rows: Job[]; clear?: () => void } | null>(null);
  const [cancelling, setCancelling] = useState<{ rows: Job[]; clear?: () => void } | null>(null);
  const ref = (j: Job) => ({ cluster: j.cluster, name: j.devpod ?? "" });
  // what may be done to a row: one's own jobs (an admin's: any) not ended,
  // a DevPod waiting in line whose name is shown (one's own, or an admin's view)
  const manageable = (j: Job) => !opts.readOnly && (isDevPod(j) ? !!j.devpod : j.canManage && !jobEnded(j));
  // run fn on each row; what fails is said, the rest goes on
  const each = async (rows: Job[], fn: (j: Job) => Promise<unknown>, clear?: () => void) => {
    opts.onError("");
    const failed: string[] = [];
    for (const j of rows) {
      try {
        await fn(j);
      } catch (e) {
        failed.push(`${j.id}：${failure(e)}`);
      }
    }
    if (failed.length) opts.onError(failed.join("；"));
    else clear?.();
    void qc.invalidateQueries({ queryKey: ["jobs"] });
  };
  const holdAll = (rows: Job[], held: boolean, clear?: () => void) => void each(rows.filter((j) => !isDevPod(j)), (j) => patchJob(j.id, { held }), clear);
  const rowActions = (j: Job): RowAction[] => {
    if (opts.readOnly) return [];
    if (isDevPod(j)) {
      if (!j.devpod) return [];
      return [
        { label: "改优先级…", onSelect: () => setPrioritizing({ rows: [j] }) },
        { label: "取消排队", danger: true, onSelect: () => void each([j], (x) => patchDevPod(ref(x), false)) },
      ];
    }
    if (!j.canManage) return [];
    if (jobEnded(j)) return [{ label: "重新提交", onSelect: () => void each([j], (x) => resubmitJob(x.id)) }];
    return [
      { label: "改优先级…", onSelect: () => setPrioritizing({ rows: [j] }) },
      ...(j.phase === "Queued" ? [j.held ? { label: "恢复", onSelect: () => holdAll([j], false) } : { label: "暂停", onSelect: () => holdAll([j], true) }] : []),
      { label: "取消任务…", danger: true, onSelect: () => setCancelling({ rows: [j] }) },
    ];
  };
  const bulkActions = (rows: Job[], clear: () => void): RowAction[] => {
    const waiting = rows.filter((j) => !isDevPod(j) && j.phase === "Queued");
    return [
      { label: "改优先级…", onSelect: () => setPrioritizing({ rows, clear }) },
      { label: "暂停", disabled: !waiting.some((j) => !j.held), onSelect: () => holdAll(waiting.filter((j) => !j.held), true, clear) },
      { label: "恢复", disabled: !waiting.some((j) => j.held), onSelect: () => holdAll(waiting.filter((j) => j.held), false, clear) },
      { label: "取消…", danger: true, onSelect: () => setCancelling({ rows, clear }) },
    ];
  };

  const rowActionsNow = useRef(rowActions);
  rowActionsNow.current = rowActions;
  const { now } = opts;
  const key = opts.columns.join(",");
  const timed = opts.columns.includes("time");
  const reasons = opts.columns.includes("reason");
  const columns = useMemo<ColumnDef<Job>[]>(() => {
    // no sorting by column: the lists are in the line's order, then the last
    // ended first, and only partly loaded
    const all: Record<JobColumn, ColumnDef<Job>> = {
      position: { id: "position", header: "排位", meta: { priority: 1, width: 48 }, cell: ({ row }) => <Lead j={row.original} /> },
      job: {
        id: "job",
        header: "任务",
        meta: { priority: 1, width: 220, pin: "left" },
        cell: ({ row }) => (
          <span className="inline-flex min-w-0 items-center gap-1">
            <span className={`mono truncate ${row.original.mine ? "font-medium" : ""}`}>{`${row.original.id}${row.original.title ? ` · ${row.original.title}` : ""}`}</span>
            {row.original.preemptible && (
              <span title="可被抢占" className="text-warm">
                ⚡
              </span>
            )}
          </span>
        ),
      },
      owner: { id: "owner", header: "用户", meta: { priority: 1, width: 100, mono: true }, cell: ({ row }) => row.original.owner },
      state: { id: "state", header: "状态", meta: { priority: 1, width: reasons ? 76 : 240 }, cell: ({ row }) => <StateCell j={row.original} now={now} timed={timed} reasons={reasons} /> },
      reason: { id: "reason", header: "原因", meta: { priority: 2, width: 260 }, cell: ({ row }) => <ReasonCell j={row.original} now={now} timed={timed} /> },
      time: { id: "time", header: "用时 / 预计", meta: { priority: 1, width: 170 }, cell: ({ row }) => <TimeCell j={row.original} /> },
      where: { id: "where", header: "在哪", meta: { priority: 1, width: 150, mono: true }, cell: ({ row }) => whereText(row.original) },
      cluster: { id: "cluster", header: "集群", meta: { priority: 2, width: 110, mono: true }, cell: ({ row }) => row.original.cluster ?? (row.original.partition ? `分区 ${row.original.partition}` : "") },
      size: { id: "size", header: "规模", meta: { priority: 1, width: 110 }, cell: ({ row }) => sizeText(row.original) },
      priority: { id: "priority", header: "优先级", meta: { priority: 2, width: 64 }, cell: ({ row }) => row.original.priority },
      limit: { id: "limit", header: "时长上限", meta: { priority: 2, width: 80 }, cell: ({ row }) => (isDevPod(row.original) ? "—" : fmtHours(row.original.timeLimitSeconds * 1000)) },
      submitted: { id: "submitted", header: "提交于", meta: { priority: 3, width: 134 }, cell: ({ row }) => <span className="text-muted">{at(row.original.submitted)}</span> },
      finished: { id: "finished", header: "结束于", meta: { priority: 2, width: 134 }, cell: ({ row }) => <span className="text-muted">{row.original.finishedAt ? at(row.original.finishedAt) : "—"}</span> },
      actions: {
        id: "actions",
        header: "",
        meta: { priority: 1, width: 48, align: "right", pin: "right" },
        cell: ({ row }) => (rowActionsNow.current(row.original).length ? <ActionMenu label={`${row.original.id} 操作`} actions={() => rowActionsNow.current(row.original)} /> : null),
      },
    };
    return opts.columns.map((c) => ({ ...all[c], enableSorting: false }));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, now]);

  const dialogs: ReactNode = (
    <>
      {prioritizing && (
        <PriorityDialog
          title={prioritizing.rows.length === 1 ? `${prioritizing.rows[0].id} 的优先级` : `${prioritizing.rows.length} 项的优先级`}
          current={Math.min(...prioritizing.rows.map((j) => j.priority))}
          cluster={prioritizing.rows[0]?.cluster}
          onSubmit={(priority) => each(prioritizing.rows, (j) => (isDevPod(j) ? setQueuePriority(ref(j), priority) : patchJob(j.id, { priority })), prioritizing.clear)}
          onClose={() => setPrioritizing(null)}
        />
      )}
      <ConfirmDialog
        open={!!cancelling}
        onOpenChange={(o) => !o && setCancelling(null)}
        title={cancelling?.rows.length === 1 ? `取消 ${cancelling.rows[0].id}？` : `取消这 ${cancelling?.rows.length ?? 0} 项？`}
        confirmLabel="取消"
        danger
        onConfirm={() => {
          const c = cancelling;
          setCancelling(null);
          if (c) void each(c.rows, (j) => (isDevPod(j) ? patchDevPod(ref(j), false) : cancelJob(j.id)), c.clear);
        }}
      >
        运行中的任务会被停掉；排队中的任务和 DevPod 会离开队列。
      </ConfirmDialog>
    </>
  );
  return { columns, manageable, rowActions, bulkActions, dialogs };
}
