// 节点预约 (UI spec §5.7; access control design §12): a timeline of the
// reservable machines the access rules ask me a reservation for — drag to
// reserve, click a block of your own to change or release it — plus the
// list of my reservations and a plain form (the keyboard path). A
// reservation is a permit, not a hold: they may overlap, drawn in lanes.
import { clusterSeg, keyOf } from "../../../data/cluster";
import { useNavigate } from "react-router-dom";
import { useClusterFilter } from "../../../data/clusterFilter";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deleteReservation,
  getReservationRules,
  listMyReservations,
  listReservations,
  type NodeChoice,
  type Reservation,
} from "../../../data/api";
import { useMe, useNodeChoices } from "../../../data/queries";
import type { ColumnDef, SortingState } from "@tanstack/react-table";
import { ActionMenu } from "../../../design/ActionMenu";
import { Badge } from "../../../design/Badge";
import { useBulkRun } from "../../../design/BulkToast";
import { DataTable, type RowAction } from "../../../design/DataTable";
import { copyText } from "../../../design/Copy";
import { Button } from "../../../design/Button";
import { ConfirmDialog } from "../../../design/ConfirmDialog";
import { phaseLabel, ReservationDetails } from "./ReservationDetails";
import { EmptyState } from "../../../design/EmptyState";
import { Notice } from "../../../design/Form";
import { Panel } from "../../../design/Panel";
import { useNow } from "../../../lib/useNow";
import { useTopic } from "../../../data/ws/hooks";
import { useSecond } from "../../../design/Clock";
import { LiveMark } from "../../../design/LiveMark";
import { MineStrip } from "./MineStrip";
import { apiMessage, nodeKey, num, ReserveDialog, type Draft } from "./ReserveDialog";
import { LoadMore } from "../../audit/common";
import {
  amountOf,
  bookedAt,
  capOf,
  dayStart,
  fmtAmount,
  fmtClock,
  fmtDay,
  fmtSpan,
  fmtTime,
  fromNow,
  selection,
  slotStart,
  stackBand,
} from "../../../lib/reservations";

const DAY = 86_400_000;
const RANGES = [3, 7, 14] as const;

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const resKey = (b: Reservation) => `${b.cluster ?? ""}/${b.id}`;
const isLive = (b: Reservation) => b.phase === "Upcoming" || b.phase === "Active";
const phaseOrder: Record<Reservation["phase"], number> = { Active: 0, Upcoming: 1, Ended: 2, Cancelled: 3 };

/** the columns of my reservations: a list like the DevPod list */
function mineColumns(user: () => string, actions: (b: Reservation) => React.ReactNode): ColumnDef<Reservation, unknown>[] {
  return [
    {
      id: "node",
      header: "节点",
      accessorFn: (b) => `${b.cluster ?? ""} ${b.node}`,
      meta: { priority: 1, width: 260 },
      cell: ({ row: { original: b } }) => (
        <span className="mono" title={b.cluster ? `${b.cluster} · ${b.node}` : b.node}>
          {b.cluster && <span className="text-muted">{b.cluster} </span>}
          {b.node}
        </span>
      ),
    },
    { id: "start", header: "开始", accessorFn: (b) => Date.parse(b.start), meta: { priority: 1, width: 130, mono: true }, cell: ({ row }) => fmtTime(row.original.start) },
    { id: "end", header: "结束", accessorFn: (b) => Date.parse(b.end), meta: { priority: 2, width: 130, mono: true }, cell: ({ row }) => fmtTime(row.original.end) },
    {
      id: "length",
      header: "时长",
      accessorFn: (b) => Date.parse(b.end) - Date.parse(b.start),
      meta: { priority: 3, width: 110 },
      cell: ({ getValue }) => fmtSpan(getValue() as number),
    },
    { id: "amount", header: "资源", accessorFn: (b) => fmtAmount(b), meta: { priority: 2, width: 120 } },
    {
      id: "phase",
      header: "状态",
      accessorFn: (b) => phaseOrder[b.phase],
      meta: { priority: 1, width: 170 },
      cell: ({ row: { original: b } }) => (
        <>
          <Badge tone={b.phase === "Active" ? "run" : b.phase === "Upcoming" ? "accent" : "neutral"}>{phaseLabel[b.phase]}</Badge>
          {b.phase === "Cancelled" && b.cancelledBy && b.cancelledBy !== user() && <span className="ml-1 text-muted">由 {b.cancelledBy} 取消</span>}
        </>
      ),
    },
    {
      id: "purpose",
      header: "用途",
      accessorFn: (b) => b.purpose ?? "",
      meta: { priority: 2, width: 200 },
      cell: ({ getValue }) => <span title={getValue() as string}>{getValue() as string}</span>,
    },
    { id: "actions", header: "", enableSorting: false, meta: { priority: 1, width: 48, align: "right", pin: "right" }, cell: ({ row }) => actions(row.original) },
  ];
}

/** One node's row: blocks, the now line, and drag-to-reserve on free time. */
/** NowLine: where now is in a track of [from, to), by the console's clock
 *  (skew: its difference from this machine's) — the line, and what is past
 *  dimmed (it is not reservable). It runs by the second, and redraws itself
 *  alone (design 2026-12-01). */
export function NowLine({ from, to, skew }: { from: number; to: number; skew: number }) {
  useSecond();
  const now = Date.now() + skew;
  const at = Math.min(100, Math.max(0, ((now - from) / (to - from)) * 100));
  return (
    <>
      <div data-testid="past" className="pointer-events-none absolute inset-y-0 left-0 bg-sunk/70" style={{ width: `${at}%` }} />
      {now > from && now < to && <div data-testid="now-line" className="pointer-events-none absolute inset-y-0 z-[1] w-px bg-fail" style={{ left: `${at}%` }} aria-hidden />}
    </>
  );
}

function Row({
  node,
  blocks,
  from,
  to,
  now,
  gran,
  index,
  sel,
  bad,
  label,
  trackW,
  partial,
  skew,
  onPick,
}: {
  /** the console's clock less this machine's (ms): where the now line is */
  skew: number;
  node: NodeChoice;
  blocks: Reservation[];
  /** its cluster's reservations may be of part of a machine: a GPU band and a CPU band */
  partial: boolean;
  from: number;
  to: number;
  now: number;
  gran: number;
  /** this row's place: what a drag across rows reads */
  index: number;
  /** the time a drag picks, when the drag takes this row in */
  sel: [number, number] | null;
  bad: boolean;
  /** the drag's time is said on the top row it takes in only */
  label: boolean;
  /** the track's width in px (the whole window at the zoom); 0: not measured, fill the row */
  trackW: number;
  onPick: (b: Reservation) => void;
}) {
  void gran;
  const pct = (t: number) => `${Math.min(100, Math.max(0, ((t - from) / (to - from)) * 100))}%`;
  const cap = capOf(node);
  // each machine is a GPU band (when it has cards) and a CPU band: a
  // reservation is in each at its share of it, stacked from the bottom;
  // reservations may overlap past what the machine has: the band grows to
  // hold them all (top: its units, past cap), a line where the machine ends
  const bands = useMemo(() => {
    const out: { key: "gpu" | "cpu"; label: string; h: number; cap: number; pick: (b: Reservation) => number }[] = [];
    if (cap.gpu > 0) out.push({ key: "gpu", label: "GPU", h: Math.min(64, Math.max(24, 6 * cap.gpu)), cap: cap.gpu, pick: (b) => amountOf(b, cap).gpu });
    out.push({ key: "cpu", label: "CPU", h: out.length ? 24 : 36, cap: cap.cpu, pick: (b) => amountOf(b, cap).cpu });
    // whole machines (and none of part left from when parts were allowed):
    // one band — a reservation fills it, a queue job takes its cards
    const split =
      partial ||
      // one of part left from when parts were allowed, still in the window
      blocks.some((b) => !b.job && (b.gpu != null || b.cpu != null) && Date.parse(b.end) > from) ||
      // a queue job of cores and no cards on a machine of cards: its CPU band shows it
      (cap.gpu > 0 && blocks.some((b) => !!b.job && !((b.gpu ?? 0) > 0)));
    const shown = split ? out : out.slice(0, 1).map((band) => ({ ...band, h: Math.max(band.h, 36) }));
    return shown.map((band) => {
      const stack = band.cap > 0 ? stackBand(blocks, band.cap, band.pick) : null;
      const top = stack ? Math.max(band.cap, ...[...stack.values()].map((v) => v.y1)) : band.cap;
      return { ...band, stack, top, h: band.cap > 0 ? (band.h * top) / band.cap : band.h };
    });
  }, [blocks, cap.gpu, cap.cpu, partial, from]); // eslint-disable-line react-hooks/exhaustive-deps
  // the band a reservation is said (and picked) in: the first it shows in
  const primary = (b: Reservation) => bands.find((band) => band.cap <= 0 || band.pick(b) > 0)?.key ?? "cpu";
  const [hot, setHot] = useState<string | null>(null);
  const [hoverT, setHoverT] = useState<number | null>(null);
  const booked = bookedAt(blocks, hoverT ?? now, cap);
  return (
    <div data-row={index} className="flex items-stretch border-b border-line last:border-0">
      <div className="sticky left-0 z-10 w-28 shrink-0 border-r border-line bg-surface px-2 py-1.5 sm:w-52" title={node.name}>
        <div className="mono break-all text-xs font-medium">
          {node.cluster && <span className="mr-1 font-normal text-muted">{node.cluster}</span>}
          {node.name}
        </div>
        <div className="truncate text-[11px] text-muted">{node.gpuTotal > 0 ? `${node.gpuModel ?? "GPU"} ×${node.gpuTotal}` : `${Math.round(node.cpu.allocatable)} 核`}</div>
        {/* what is reserved at now, or at the time under the pointer */}
        <div className="mono text-[10px] leading-tight text-faint">
          {bands.map((band) => (
            <div key={band.key}>{`${band.label} ${num(band.key === "gpu" ? booked.gpu : booked.cpu)}/${num(band.cap)}`}</div>
          ))}
        </div>
      </div>
      <div
        data-track
        role="group"
        aria-label={`${node.name} 的预约`}
        // touch: the browser pans (sideways through the days, down the page); a tap reserves
        className={`relative cursor-crosshair touch-pan-x touch-pan-y select-none ${trackW > 0 ? "shrink-0" : "min-w-0 flex-1"}`}
        style={{ height: 8 + bands.reduce((h, band) => h + band.h, 0) + (bands.length - 1) * 2, ...(trackW > 0 ? { width: trackW } : {}) }}
        onMouseMove={(e) => {
          const r = e.currentTarget.getBoundingClientRect();
          if (r.width > 0) setHoverT(from + ((e.clientX - r.left) / r.width) * (to - from));
        }}
        onMouseLeave={() => setHoverT(null)}
      >
        {/* past time is not reservable; now is a line that moves */}
        <NowLine from={from} to={to} skew={skew} />
        {Array.from({ length: Math.round((to - from) / DAY) - 1 }, (_, i) => (
          <div key={i} className="pointer-events-none absolute inset-y-0 w-px bg-line" style={{ left: pct(from + (i + 1) * DAY) }} />
        ))}
        {bands.map((band, bi) => {
          const top = 4 + bands.slice(0, bi).reduce((h, x) => h + x.h + 2, 0);
          return (
            <div key={band.key} data-band={band.key} className="pointer-events-none absolute inset-x-0 border-y border-line/40" style={{ top, height: band.h }}>
              {band.top > band.cap && (
                <div data-cap title="机器容量" className="absolute inset-x-0 border-t border-dashed border-fail" style={{ bottom: (band.cap / band.top) * band.h }} />
              )}
              {blocks.map((b) => {
                const units = band.pick(b);
                const at = band.stack?.get(b.id);
                // a machine whose capacity is not known: every one fills the band
                const [y0, y1, over] = band.cap > 0 && at ? [at.y0 / band.top, at.y1 / band.top, at.over] : [0, 1, false];
                if (band.cap > 0 && !(units > 0)) return null;
                const h = Math.max(2, (y1 - y0) * band.h);
                const bad = over || b.overbooked;
                // a queue job's rank: light, striped, dashed (lighter still when it may be stopped)
                const cls = b.job
                  ? `border-dashed bg-surface ${b.job.preemptible ? "border-line text-faint" : "border-line-strong text-muted"} ${hot === b.id ? "ring-2 ring-accent" : ""}`
                  : // over the machine: its border alone (another border class beside it would win)
                    `${b.mine ? "bg-accent-soft text-accent" : "bg-sunk text-muted"} ${bad ? "border-fail" : b.mine ? "border-accent" : "border-line-strong"} ${hot === b.id ? "ring-2 ring-accent" : ""}`;
                const style = {
                  left: pct(Date.parse(b.start)),
                  width: `calc(${pct(Date.parse(b.end))} - ${pct(Date.parse(b.start))})`,
                  minWidth: 16,
                  bottom: y0 * band.h,
                  height: h,
                  ...(b.job ? { backgroundImage: "repeating-linear-gradient(135deg, var(--color-line) 0 2px, transparent 2px 7px)" } : {}),
                };
                const title = b.job
                  ? `队列任务 ${b.job.id}${b.job.title ? ` · ${b.job.title}` : ""}：${b.user} · ${fmtAmount(b)} · 最晚到 ${fmtTime(b.end)}${
                      b.job.preemptible ? "\n可被抢占：预约开始时它会重新排队" : "\n不可抢占：预约要给它留出空间"
                    }`
                  : `${b.user}：${fmtTime(b.start)} – ${fmtTime(b.end)}（${phaseLabel[b.phase]}）· ${fmtAmount(b)}${bad ? " · 超出机器容量" : ""}${b.purpose ? `\n${b.purpose}` : ""}`;
                const hover = { onMouseEnter: () => setHot(b.id), onMouseLeave: () => setHot(null) };
                const common = { "data-res": b.id, "data-hot": hot === b.id ? "true" : undefined, title, style, ...hover };
                if (primary(b) !== band.key)
                  return <div key={b.id} aria-hidden {...common} onClick={() => onPick(b)} className={`pointer-events-auto absolute cursor-pointer overflow-hidden rounded border ${cls}`} />;
                const text = b.job
                  ? `${b.job.preemptible ? "⚡" : ""}队列 ${b.job.id} · ${b.mine ? "我" : b.user} · 至 ${fmtClock(b.end)}`
                  : `${b.mine ? "我" : b.user} · ${fmtClock(b.start)}–${fmtClock(b.end)}${b.purpose ? ` · ${b.purpose}` : ""}`;
                return (
                  <button
                    key={b.id}
                    type="button"
                    aria-label={text}
                    {...common}
                    onClick={() => onPick(b)}
                    className={`pointer-events-auto absolute overflow-hidden rounded border px-1 text-left text-[11px] leading-[14px] whitespace-nowrap hover:brightness-95 ${cls}`}
                  >
                    {h >= 14 ? text : null}
                  </button>
                );
              })}
            </div>
          );
        })}
        {sel && (
          <div
            className={`pointer-events-none absolute inset-y-0.5 rounded border-2 border-dashed text-[11px] ${bad ? "border-fail bg-fail-soft text-fail" : "border-accent bg-accent-soft/60 text-accent"}`}
            style={{ left: pct(sel[0]), width: `calc(${pct(sel[1])} - ${pct(sel[0])})` }}
          >
            {label && (
              <span className="absolute -top-4 left-0 whitespace-nowrap rounded bg-surface px-1 font-medium shadow-sm">
                {fmtClock(sel[0])}–{fmtClock(sel[1])} · {fmtSpan(sel[1] - sel[0])}
                {bad && " · 不可预约"}
              </span>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

export function ReservationsPage() {
  const me = useMe().data;
  const qc = useQueryClient();
  const nav = useNavigate();
  const tick = useNow(30_000).getTime();
  const [days, setDays] = useState<(typeof RANGES)[number]>(3);
  const rules = useQuery({ queryKey: ["reservation-rules"], queryFn: getReservationRules, staleTime: 300_000, retry: false });
  const nodesQ = useNodeChoices();
  // the server's clock decides what "now" is
  const skew = useMemo(() => (rules.data ? Date.parse(rules.data.now) - Date.now() : 0), [rules.data]);
  const now = tick + skew;
  const from = dayStart(now);
  // the timeline holds the whole window one may reserve in (00:00 today to
  // the furthest bookable moment); the zoom says how many days fit a screen
  const ahead = rules.data && rules.data.maxAdvanceSeconds > 0 ? rules.data.maxAdvanceSeconds * 1000 : 14 * DAY;
  const spanDays = Math.max(days, Math.ceil((now + ahead - from) / DAY));
  const to = from + spanDays * DAY;
  // the width the track has on screen: the scroller's, less the name column
  const scroller = useRef<HTMLDivElement | null>(null);
  const nameCol = useRef<HTMLDivElement | null>(null);
  const [vis, setVis] = useState(0);
  const measure = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    const w = el.clientWidth - (nameCol.current?.offsetWidth ?? 0);
    setVis((v) => (Math.abs(v - w) > 0.5 ? w : v));
  }, []);
  const scrollerRef = useCallback(
    (el: HTMLDivElement | null) => {
      scroller.current = el;
      if (el) measure();
    },
    [measure],
  );
  useEffect(() => {
    window.addEventListener("resize", measure);
    const el = scroller.current;
    const ro = el && typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => measure()) : null;
    if (el) ro?.observe(el);
    return () => {
      window.removeEventListener("resize", measure);
      ro?.disconnect();
    };
    // the scroller comes with the machines
  }, [measure, nodesQ.data]);
  const trackW = vis > 0 ? Math.round((vis * spanDays) / days) : 0;
  // opened, or zoomed: now a little in from the left
  const placed = useRef("");
  useLayoutEffect(() => {
    const el = scroller.current;
    const key = `${days}:${from}:${trackW > 0}`;
    if (!el || trackW <= 0 || placed.current === key) return;
    placed.current = key;
    el.scrollLeft = Math.max(0, ((now - from) / (to - from)) * trackW - vis * 0.1);
  });
  // a touch that may be a tap (no move): where it went down
  const tap = useRef<{ x: number; y: number; track: HTMLElement; row: number } | null>(null);
  const listFrom = from - 30 * DAY;
  // the whole window the timeline shows: its topic's, pushed as it changes;
  // the socket away, asked for every 30 s
  const winFrom = new Date(listFrom).toISOString();
  const winTo = new Date(to).toISOString();
  const { fed } = useTopic({ topic: "reservations", params: { from: winFrom, to: winTo }, queryKey: ["reservations", winFrom, winTo], enabled: !!rules.data });
  const q = useQuery({
    queryKey: ["reservations", winFrom, winTo],
    queryFn: () => listReservations(winFrom, winTo),
    refetchInterval: fed ? false : 30_000,
    enabled: !!rules.data,
  });
  // my reservations, of any time: a page at a time, the latest first
  const mineQ = useInfiniteQuery({
    queryKey: ["reservations", "mine"],
    queryFn: ({ pageParam }) => listMyReservations(pageParam || undefined),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
    refetchInterval: 30_000,
    enabled: !!rules.data,
  });
  // one of the viewer's own changed in the window (made, moved, ended —
  // here or elsewhere): their list of all times is asked for again
  const mineSig = (q.data?.items ?? [])
    .filter((b) => b.mine)
    .map((b) => `${b.id}|${b.start}|${b.end}|${b.phase}`)
    .join(",");
  const mineWas = useRef<string | null>(null);
  useEffect(() => {
    if (!q.data) return;
    if (mineWas.current !== null && mineWas.current !== mineSig) void qc.invalidateQueries({ queryKey: ["reservations", "mine"] });
    mineWas.current = mineSig;
  }, [mineSig, q.data, qc]);
  const { matches } = useClusterFilter();
  const [draft, setDraft] = useState<Draft | null>(null);
  const [picked, setPicked] = useState<Reservation | null>(null);
  const [cancel, setCancel] = useState<Reservation | null>(null);
  // a drag on the timeline, from one row's time to another's: the rows
  // between, every one, for the time between (a rectangle)
  const [drag, setDrag] = useState<{ a: number; b: number; r0: number; r1: number } | null>(null);
  const dragTrack = useRef<HTMLElement | null>(null);
  // my reservations: a list like the DevPod list; several cancelled at once
  const [sorting, setSorting] = useState<SortingState>([{ id: "start", desc: true }]);
  const [bulkCancel, setBulkCancel] = useState<{ rows: Reservation[]; clear: () => void } | null>(null);
  const bulk = useBulkRun();
  // the ⋯ menu is in the (memoised) columns: it asks for what is current
  const rowActionsNow = useRef<(b: Reservation) => RowAction[]>(() => []);
  const userNow = useRef("");
  userNow.current = me?.user ?? "";
  const mineCols = useMemo(() => mineColumns(() => userNow.current, (b) => <ActionMenu label={`${b.node} ${fmtTime(b.start)} 操作`} actions={() => rowActionsNow.current(b)} />), []);
  const del = useMutation({
    mutationFn: (r: Reservation) => deleteReservation(r),
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: ["reservations"] });
      void qc.invalidateQueries({ queryKey: ["node-choices"] });
    },
  });

  if (rules.isError) return <EmptyState tone="error" title="节点预约不可用" hint={apiMessage(rules.error)} />;
  if (!rules.data || !me) return <EmptyState title="加载中…" />;
  const g = rules.data.granularitySeconds * 1000;
  const all = (q.data?.items ?? []).filter(matches);
  const live = all.filter((b) => b.phase !== "Cancelled");
  // what running queue jobs hold, drawn beside the reservations; one that
  // may not be stopped also leaves less to reserve
  const holds: Reservation[] = (q.data?.jobs ?? []).filter(matches).map((h) => ({
    cluster: h.cluster,
    id: `job-${h.id}-${h.rank}`,
    node: h.node,
    user: h.owner,
    start: h.start,
    end: h.end,
    phase: "Active",
    mine: h.mine,
    gpu: h.gpu,
    cpu: h.cpu,
    job: { id: h.id, title: h.title, preemptible: h.preemptible },
  }));
  const pick = (b: Reservation) => (b.job ? nav(`/queue/${clusterSeg(b.cluster)}/${b.job.id}`) : setPicked(b));
  // the reservable machines I may use, whether I need a reservation there or not — of
  // clusters whose reservations are these (not another mode's, nor paused)
  const nodes = (nodesQ.data?.items ?? []).filter((n) => n.reservable && !n.reservationMode && (n.access !== "denied" || n.manageReservations) && matches(n));
  // a machine read-only to the viewer is a row of the timeline (its reservations are theirs to see), not one to reserve
  const canReserve = (n: NodeChoice | undefined) => !!n && (n.access !== "view" || !!n.manageReservations);
  const reservable = nodes.filter(canReserve);
  // whether a cluster's reservations may be of part of a machine (a console of before says nothing: they may)
  const partialIn = (cluster?: string) => {
    const m = q.data?.partial;
    return m ? (m[cluster ?? ""] ?? false) : true;
  };
  const mine = (mineQ.data?.pages.flatMap((p) => p.items) ?? []).filter((b) => b.mine && matches(b));
  const cancelAll = async (rows: Reservation[], clear: () => void) => {
    setBulkCancel(null);
    await bulk.run("取消预约", rows, (b) => deleteReservation(b).catch((e) => Promise.reject(new Error(apiMessage(e)))), (b) => `${b.node} ${fmtTime(b.start)}`);
    clear();
    void qc.invalidateQueries({ queryKey: ["reservations"] });
    void qc.invalidateQueries({ queryKey: ["node-choices"] });
  };
  const rowActions = (b: Reservation): RowAction[] => [
    ...(isLive(b)
      ? [
          { label: "修改", onSelect: () => open(b) },
          { label: b.phase === "Active" ? "提前释放" : "取消", danger: true, onSelect: () => setCancel(b) },
        ]
      : []),
    { label: "复制节点名", onSelect: () => void copyText(b.node) },
  ];
  rowActionsNow.current = rowActions;
  const bulkActions = (rows: Reservation[], clear: () => void): RowAction[] => {
    const can = rows.filter(isLive);
    return [
      {
        label: `取消所选（${can.length}）`,
        danger: true,
        disabled: can.length === 0,
        title: can.length === 0 ? "所选的都已结束或已取消" : undefined,
        onSelect: () => setBulkCancel({ rows: can, clear }),
      },
      { label: "复制节点名", onSelect: () => void copyText([...new Set(rows.map((b) => b.node))].join("\n")) },
    ];
  };
  // opened as it is: a change goes in only where made (a purpose alone moves no end)
  const open = (b: Reservation) => setDraft({ node: nodeKey(b), start: Date.parse(b.start), end: Date.parse(b.end), edit: b });
  // from the slot now is in, so the reservation covers now: no gap
  const first = slotStart(now, g);
  const timeAt = (track: HTMLElement, clientX: number) => {
    const r = track.getBoundingClientRect();
    return from + (r.width > 0 ? Math.min(1, Math.max(0, (clientX - r.left) / r.width)) : 0) * (to - from);
  };
  // the row under the pointer, anywhere in it (its name too)
  const rowAt = (x: number, y: number) =>
    typeof document.elementFromPoint === "function" ? ((document.elementFromPoint(x, y) as HTMLElement | null)?.closest<HTMLElement>("[data-row]") ?? null) : null;
  // a drag that starts in the past starts now (the slot now is in)
  const dragSel = drag ? fromNow(selection(drag.a, drag.b, g), first) : null;
  const dragBad = !!dragSel && dragSel[0] < first;
  const rowsOf: [number, number] = drag ? [Math.min(drag.r0, drag.r1), Math.max(drag.r0, drag.r1)] : [-1, -1];

  return (
    <div className="space-y-3 p-3">
      <div className="flex flex-wrap items-center gap-2">
        <div role="radiogroup" aria-label="时间范围" className="inline-flex rounded-md border border-line bg-sunk p-0.5 text-xs">
          {RANGES.map((d) => (
            <button key={d} type="button" role="radio" aria-checked={days === d} onClick={() => setDays(d)} className={`rounded px-2.5 py-0.5 ${days === d ? "bg-surface font-medium shadow-sm" : "text-muted hover:text-ink"}`}>
              {d} 天
            </button>
          ))}
        </div>
        <span className="flex-1" />
        <LiveMark fed={fed} />
        <Button variant="primary" disabled={reservable.length === 0} onClick={() => setDraft({ node: keyOf(reservable[0]), start: first, end: first + Math.max(2 * g, HOUR) })}>
          预约节点
        </Button>
      </div>
      <MineStrip />
      <Panel title="时间轴">
        {nodes.length === 0 ? (
          <EmptyState title="没有你能预约的机器" hint={me.admin ? "在「节点」页把节点设为可预约；谁需要预约由「访问控制」的规则决定。" : "还没有向你开放预约的机器。"} />
        ) : (
          <div>
          <div ref={scrollerRef} data-timeline className="relative overflow-x-auto">
            <div className="flex w-max min-w-full border-b border-line text-[11px] text-muted">
              <div ref={nameCol} className="sticky left-0 z-10 w-28 shrink-0 border-r border-line bg-surface px-2 py-1 sm:w-52">
                节点
              </div>
              <div className={`relative h-6 ${trackW > 0 ? "shrink-0" : "min-w-0 flex-1"}`} style={trackW > 0 ? { width: trackW } : undefined}>
                {Array.from({ length: spanDays }, (_, i) => (
                  <span key={i} className="absolute top-1 truncate pl-1" style={{ left: `${(i / spanDays) * 100}%`, width: `${100 / spanDays}%` }}>
                    {fmtDay(from + i * DAY)}
                  </span>
                ))}
              </div>
            </div>
            <div
              className={`w-max min-w-full ${drag ? "select-none" : ""}`}
              onPointerDown={(e) => {
                const target = e.target as HTMLElement;
                const track = target.closest<HTMLElement>("[data-track]");
                const row = target.closest<HTMLElement>("[data-row]");
                if (target.closest("button, [data-res]") || !track || !row) return;
                if (e.pointerType === "touch" || e.pointerType === "pen") {
                  // the browser pans on a swipe (finger or pen); a tap (no move) reserves there
                  tap.current = { x: e.clientX, y: e.clientY, track, row: Number(row.dataset.row) };
                  return;
                }
                e.preventDefault(); // a drag, not the start of a text selection
                e.currentTarget.setPointerCapture?.(e.pointerId);
                dragTrack.current = track;
                const t = timeAt(track, e.clientX);
                const r = Number(row.dataset.row);
                setDrag({ a: t, b: t, r0: r, r1: r });
              }}
              onPointerMove={(e) => {
                if (tap.current && Math.hypot(e.clientX - tap.current.x, e.clientY - tap.current.y) > 8) tap.current = null; // a swipe
                if (!drag || !dragTrack.current) return;
                const over = rowAt(e.clientX, e.clientY);
                setDrag({ ...drag, b: timeAt(dragTrack.current, e.clientX), r1: over ? Number(over.dataset.row) : drag.r1 });
              }}
              onPointerUp={(e) => {
                if (e.pointerType === "touch" || e.pointerType === "pen") {
                  const t = tap.current;
                  tap.current = null;
                  if (t && Math.hypot(e.clientX - t.x, e.clientY - t.y) <= 8 && canReserve(nodes[t.row])) {
                    const at = Math.max(first, slotStart(timeAt(t.track, t.x), g));
                    const k = keyOf(nodes[t.row]);
                    setDraft({ node: k, nodes: [k], start: at, end: at + Math.max(2 * g, HOUR) });
                  }
                  return;
                }
                if (dragSel && !dragBad) {
                  const picked = nodes.slice(rowsOf[0], rowsOf[1] + 1).filter(canReserve).map(keyOf);
                  if (picked.length > 0) setDraft({ node: picked[0], nodes: picked, start: dragSel[0], end: dragSel[1] });
                }
                setDrag(null);
              }}
              onPointerCancel={() => {
                tap.current = null;
                setDrag(null);
              }}
            >
              {nodes.map((n, i) => (
                <Row
                  key={keyOf(n)}
                  node={n}
                  blocks={[...live, ...holds].filter((b) => nodeKey(b) === keyOf(n))}
                  from={from}
                  to={to}
                  now={now}
                  skew={skew}
                  gran={g}
                  index={i}
                  sel={dragSel && i >= rowsOf[0] && i <= rowsOf[1] ? dragSel : null}
                  bad={dragBad}
                  label={i === rowsOf[0]}
                  trackW={trackW}
                  partial={partialIn(n.cluster)}
                  onPick={pick}
                />
              ))}
            </div>
          </div>
            <div className="flex flex-wrap gap-x-4 gap-y-1 border-t border-line px-2 py-1.5 text-[11px] text-muted">
              <span className="inline-flex items-center gap-1">
                <span className="h-2.5 w-4 rounded border border-accent bg-accent-soft" /> 我的预约
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="h-2.5 w-4 rounded border border-line-strong bg-sunk" /> 他人的预约（写有用户名）
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="h-3 w-px bg-fail" /> 现在
              </span>
            </div>
          </div>
        )}
      </Panel>
      <Panel title="我的预约">
        {mine.length === 0 ? (
          <EmptyState title={mineQ.isLoading ? "加载中…" : mineQ.isError ? `加载失败：${apiMessage(mineQ.error)}` : "你还没有预约"} />
        ) : (
          <DataTable<Reservation>
            label="我的预约"
            storageKey="my-reservations"
            data={mine}
            columns={mineCols}
            getRowId={resKey}
            sorting={sorting}
            onSortingChange={setSorting}
            selectable
            onRowClick={(b) => isLive(b) && open(b)}
            bulkBar={(rows, clear) =>
              bulkActions(rows, clear).map((a) => (
                <Button key={a.label} variant={a.danger ? "danger" : undefined} disabled={a.disabled} title={a.title} onClick={a.onSelect}>
                  {a.label}
                </Button>
              ))
            }
            rowMenu={(rows, isBulk, clear) => (isBulk ? bulkActions(rows, clear) : rowActions(rows[0]))}
          />
        )}
        <LoadMore hasMore={mineQ.hasNextPage} busy={mineQ.isFetchingNextPage} onClick={() => void mineQ.fetchNextPage()} auto />
      </Panel>
      <ConfirmDialog
        open={!!bulkCancel}
        onOpenChange={(o) => !o && setBulkCancel(null)}
        title={`取消 ${bulkCancel?.rows.length ?? 0} 份预约？`}
        confirmLabel={`取消 ${bulkCancel?.rows.length ?? 0} 份预约`}
        danger
        onConfirm={() => bulkCancel && void cancelAll(bulkCancel.rows, bulkCancel.clear)}
      >
        {bulkCancel &&
          (bulkCancel.rows.some((b) => b.phase === "Active")
            ? `其中 ${bulkCancel.rows.filter((b) => b.phase === "Active").length} 份进行中的会提前释放：你在那些机器上只靠预约运行的 DevPod 会被自动休眠。其余的直接取消。`
            : "它们都还没开始，直接取消。")}
      </ConfirmDialog>
      {bulk.toast}
      {draft && <ReserveDialog key={`${draft.node}-${draft.start}-${draft.edit?.id ?? ""}`} draft={draft} nodes={reservable} blocks={[...live, ...holds.filter((h) => !h.job?.preemptible)]} rules={rules.data} now={now} forOthers={me.admin || !!me.permissions?.manageReservations} partialIn={partialIn} onClose={() => setDraft(null)} />}
      {picked && (
        <ReservationDetails
          b={picked}
          canManage={picked.canManage ?? (picked.mine || me.admin)}
          onClose={() => setPicked(null)}
          onEdit={() => {
            const b = picked;
            setPicked(null);
            open(b);
          }}
          onCancel={() => {
            const b = picked;
            setPicked(null);
            setCancel(b);
          }}
        />
      )}
      <ConfirmDialog
        open={!!cancel}
        onOpenChange={(o) => !o && setCancel(null)}
        title={cancel?.phase === "Active" ? "提前释放这台机器？" : "取消这个预约？"}
        confirmLabel={cancel?.phase === "Active" ? "提前释放" : "取消预约"}
        danger
        onConfirm={() => {
          if (cancel) del.mutate(cancel);
          setCancel(null);
        }}
      >
        {cancel && (
          <>
            {cancel.node}，{fmtTime(cancel.start)} – {fmtTime(cancel.end)}
            {!cancel.mine && `，预约人 ${cancel.user}`}。
            {cancel.phase === "Active" && "释放后，预约人在这台机器上只靠这份预约运行的 DevPod 会被自动休眠。"}
          </>
        )}
      </ConfirmDialog>
      {del.isError && <Notice>{apiMessage(del.error)}</Notice>}
    </div>
  );
}
