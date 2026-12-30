import { useLayoutEffect, useRef, useState, type CSSProperties, type PointerEvent } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import type { NodeChoice, Reservation, ResourceType } from "./api";
import { keyOf } from "../../../data/cluster";
import { Button } from "../../../design/Button";
import { EmptyState } from "../../../design/EmptyState";
import { dayStart, fmtDay, fmtTime, fmtAmount, isPartial, isWhole, reservationAccount, reservationName } from "./lib";
import { clock, DAY, HOUR, periodText, permits, price, windowAt, type Hour, type Period, type holdsFor } from "./creditSlots";
import { credits } from "./Credits";

const styles = {
  open: "bg-[#dcf5ed] text-[#086c52] dark:bg-[#103e35] dark:text-[#68d6b3]",
  priority: "bg-[#e5efff] text-accent dark:bg-[#18345d]",
  closed: "bg-sunk text-faint",
  held: "bg-line text-muted",
  mine: "bg-[#eae5ff] text-[#6a40b5] dark:bg-[#382d59] dark:text-[#c9b4ff]",
  selected: "bg-accent text-white",
};
const legends = { open: "已开放", priority: "仅优先", closed: "未开放", held: "已占用", mine: "我的预约", selected: "已选" };
const workingHour = "bg-amber-100 text-amber-900 dark:bg-amber-950 dark:text-amber-200";
const otherHour = "bg-indigo-100 text-indigo-900 dark:bg-indigo-950 dark:text-indigo-200";

function bookingHint(b: Reservation): string {
  const channel = b.channel === "priority" ? "优先预约" : b.channel === "open" ? "开放预约" : "预约方式未知";
  return `${isPartial(b.resourceType) ? fmtAmount(b) + " · " : ""}${channel} · ${b.purpose?.trim() || "未填写用途"}`;
}

const hourLabel = (h: Hour, now: number) => {
  const state = windowAt(h, now);
  if (state === "open") return "优先、开放均可预约";
  const at = (v: string) => fmtTime(v).slice(0, 11);
  return (state === "closed" ? `优先预约 ${at(h.priorityAt)} · ` : "") + `开放预约 ${at(h.openAt)}`;
};

export function CreditSchedule({
  hours,
  now,
  nodes,
  type,
  period,
  selected,
  toggle,
  select,
  change,
  holds,
  inspect,
  disabled,
}: {
  hours: Hour[];
  now: number;
  nodes: NodeChoice[];
  type: ResourceType;
  period: Period;
  selected: string[];
  toggle: (key: string) => void;
  select: (keys: string[], period: Period, type: ResourceType) => void;
  change: (p: Period) => void;
  holds: ReturnType<typeof holdsFor>;
  inspect: (b: Reservation) => void;
  disabled: boolean;
}) {
  const grid = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(880);
  useLayoutEffect(() => {
    const el = grid.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (el.clientWidth) setWidth(el.clientWidth);
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  const narrow = width < 520;
  const labelWidth = narrow ? 130 : 178;
  const columns = Math.min(12, Math.max(3, Math.floor((width - labelWidth) / 49)));
  const [offset, setOffset] = useState(0);
  const [drag, setDrag] = useState<{ first: number; last: number; from: number; to: number; kind: ResourceType }>();
  const touch = useRef(false);
  const [hint, setHint] = useState("");
  const [sharedSlot, setSharedSlot] = useState<{ node: string; start: number }>();
  const [search, setSearch] = useState("");
  const lastOffset = Math.max(0, hours.length - columns);
  const first = Math.min(offset, lastOffset);
  const shown = hours.slice(first, first + columns);
  const visiblePeriod = periodText({ start: shown[0].time, end: shown[shown.length - 1].time + HOUR });
  const onScreen = (at: number) => shown.some((h) => h.time === at);
  const today = dayStart(now);
  const days = [...new Set(hours.map((h) => dayStart(h.time)))];
  const rows = nodes.filter((n) => `${keyOf(n)} ${n.gpuModel ?? ""}`.toLowerCase().includes(search.trim().toLowerCase()));
  const go = (index: number) => {
    setOffset(Math.max(0, Math.min(index, lastOffset)));
    setHint("");
  };
  const reveal = () => go(hours.findIndex((h) => h.time === period.start));
  const withinPeriod = (at: number) => period.start <= at && at < period.end;
  const singleCell = drag && drag.first === drag.last && drag.from === drag.to;
  const highlighted =
    drag && !(singleCell && withinPeriod(drag.from))
      ? { start: Math.min(drag.from, drag.to), end: Math.max(drag.from, drag.to) + HOUR }
      : period;
  const inRange = (at: number) => highlighted.start <= at && at < highlighted.end;
  const isRow = (i: number) => !!drag && i >= Math.min(drag.first, drag.last) && i <= Math.max(drag.first, drag.last);
  // A drag uses the resource where it starts, even if the pointer
  // crosses other halves while adding nodes or extending the time.
  const pick = (key: string, at: number, kind: ResourceType) => {
    if (withinPeriod(at) && kind === type) toggle(key);
    else select([key], withinPeriod(at) ? period : { start: at, end: at + HOUR }, kind);
  };
  const finish = () => {
    if (!drag) return;
    const keys = rows.filter((n, i) => isRow(i) && permits(n) && (drag.kind === "cpu" || n.gpuTotal > 0)).map(keyOf);
    if (singleCell && keys.length) pick(keys[0], drag.from, drag.kind);
    else if (keys.length) select(keys, highlighted, drag.kind);
    setDrag(undefined);
  };
  function begin(e: PointerEvent, i: number, at: number, kind: ResourceType) {
    touch.current = e.pointerType === "touch";
    if (disabled || e.button !== 0 || touch.current) return;
    e.preventDefault();
    setDrag({ first: i, last: i, from: at, to: at, kind });
  }
  const activeType = drag?.kind ?? type;
  return (
    <section aria-label="选择预约节点" className="min-w-0 overflow-hidden rounded-xl border border-line bg-surface">
      <div className="flex flex-wrap items-center justify-between gap-3 px-4 pt-4">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs font-medium">
          {(["gpu", "cpu", "whole"] as const).map((v) => (
            <span key={v} className="inline-flex items-center gap-1.5">
              <span aria-hidden="true" className="flex h-4 w-5 flex-col gap-px overflow-hidden rounded-[3px] bg-sunk">
                <span className={`flex-1 ${v !== "cpu" ? "bg-accent" : ""}`} />
                {v !== "whole" && <span className={`flex-1 ${v === "cpu" ? "bg-accent" : ""}`} />}
              </span>
              {v === "gpu" ? "上半格 GPU" : v === "cpu" ? "下半格 CPU" : "整机占满"}
            </span>
          ))}
        </div>
        <input
          type="search"
          value={search}
          aria-label="筛选节点"
          placeholder="搜索节点或 GPU 型号"
          onChange={(e) => setSearch(e.target.value)}
          className="h-8 w-full rounded-md border border-line bg-paper px-2.5 text-xs placeholder:text-faint sm:w-44"
        />
      </div>
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-3">
        <div className="flex max-w-full flex-wrap gap-0.5">
          {days.length > 8 ? (
            <select
              className="rounded-md border border-line bg-surface p-1.5 text-xs"
              aria-label="查看日期"
              value={dayStart(shown[0].time)}
              onChange={(e) => go(hours.findIndex((h) => dayStart(h.time) === Number(e.target.value)))}
            >
              {days.map((d) => (
                <option key={d} value={d}>
                  {fmtDay(d)}
                </option>
              ))}
            </select>
          ) : (
            days.map((d) => (
              <button
                key={d}
                type="button"
                aria-pressed={dayStart(shown[0]?.time) === d}
                className="rounded-md px-2 py-1 text-xs text-muted hover:bg-sunk aria-pressed:bg-accent-soft aria-pressed:font-semibold aria-pressed:text-accent"
                onClick={() => go(hours.findIndex((h) => dayStart(h.time) === d))}
              >
                {d === today ? "今天 " : d === today + DAY ? "明天 " : ""}
                {narrow ? fmtDay(d).split(" ")[0] : fmtDay(d)}
              </button>
            ))
          )}
        </div>
        {width >= 660 && <span className="text-xs text-muted">当前显示 {visiblePeriod}</span>}
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 border-t border-line px-4 py-2.5 text-[11px] text-muted">
        {Object.entries(legends).map(([k, label]) => (
          <span key={k} className="inline-flex items-center gap-1">
            <span className={`h-3 w-3 rounded-sm ${styles[k as keyof typeof styles]}`} />
            {label}
          </span>
        ))}
        <span className="ml-auto">北京时间 · 每格 1 小时</span>
      </div>
      <div
        ref={grid}
        className="relative max-h-[62vh] overflow-auto border-y border-line"
        onPointerLeave={() => {
          setHint("");
          setDrag(undefined);
        }}
        onPointerUp={finish}
        onPointerCancel={() => setDrag(undefined)}
      >
        <div className="grid select-none" style={{ gridTemplateColumns: `${labelWidth}px repeat(${shown.length},minmax(0,1fr))` }}>
          <div className="sticky top-0 left-0 z-30 flex flex-col justify-center gap-1 border-r border-b border-line bg-paper px-2 text-[11px] text-muted">
            <strong className="text-center text-xs text-ink">节点 · {rows.length} 台</strong>
            <div className="flex gap-1 text-[10px]">
              <span className={`flex-1 rounded text-center leading-4 ${workingHour}`}>白天</span>
              <span className={`flex-1 rounded text-center leading-4 ${otherHour}`}>夜间及周末</span>
            </div>
          </div>
          {shown.map((h) => (
            <button
              key={h.time}
              type="button"
              disabled={disabled}
              aria-pressed={inRange(h.time)}
              title={hourLabel(h, now)}
              onPointerEnter={() => setHint(hourLabel(h, now))}
              onFocus={() => setHint(hourLabel(h, now))}
              onBlur={() => setHint("")}
              onClick={() => change({ start: h.time, end: h.time + HOUR })}
              className={`sticky top-0 z-20 flex h-14 flex-col items-center justify-center gap-0.5 border-b-3 border-transparent hover:underline aria-pressed:border-accent ${h.working ? workingHour : otherHour}`}
            >
              <span className="text-[10px] tabular-nums">{fmtDay(h.time).split(" ")[0]}</span>
              <span className="text-xs font-semibold whitespace-nowrap">{clock(h.time)}</span>
              <span className="sr-only">{h.working ? "白天" : "夜间及周末"}</span>
            </button>
          ))}
          {rows.map((n, i) => {
            const key = keyOf(n);
            const checked = selected.includes(key);
            const allowed = permits(n);
            return (
              <div key={key} role="group" aria-label={`${key} 的预约`} className="contents">
                <label
                  className={`sticky left-0 z-10 flex h-[53px] min-w-0 items-center gap-1.5 border-r border-b border-line pl-2 text-xs ${checked ? "bg-accent-soft" : "bg-surface"} ${allowed ? "cursor-pointer hover:text-accent" : "text-muted"}`}
                >
                  <input
                    type="checkbox"
                    disabled={disabled || !allowed}
                    aria-label={key}
                    checked={checked}
                    onChange={() => (n.gpuTotal === 0 && type !== "cpu" ? select([key], period, "cpu") : toggle(key))}
                    className="size-3.5 shrink-0 accent-accent"
                  />
                  <span className="min-w-0 flex-1">
                    <span className="mono block truncate font-semibold" title={key}>
                      {n.cluster && <span className="font-normal text-muted">{n.cluster} / </span>}
                      {n.name}
                    </span>
                    <span className="mt-0.5 flex items-center whitespace-nowrap text-[10px] text-muted" title={n.gpuModel}>
                      {!allowed ? "只读 · " : n.ready === false ? "未就绪 · " : ""}
                      {n.gpuTotal > 0 && (
                        <>
                          <span className="truncate">{n.gpuModel || "GPU"}</span>
                          <span className="shrink-0">×{n.gpuTotal} ·&nbsp;</span>
                        </>
                      )}
                      <span className="shrink-0">{n.cpu.allocatable} 核</span>
                    </span>
                  </span>
                  {!narrow && (
                    <span
                      aria-hidden="true"
                      className="grid h-full w-9 shrink-0 grid-rows-2 place-items-center border-l border-line text-[10px] text-muted"
                    >
                      <span>{n.gpuTotal > 0 ? "GPU" : "—"}</span>
                      <span>CPU</span>
                    </span>
                  )}
                </label>
                {shown.map((h) => {
                  const chosen = inRange(h.time) && (checked || (isRow(i) && allowed)) && (activeType === "cpu" || n.gpuTotal > 0);
                  return (
                    <HourCell
                      key={h.time}
                      node={n}
                      hour={h}
                      now={now}
                      holds={holds}
                      whole={type === "whole"}
                      chosen={chosen ? activeType : undefined}
                      disabled={disabled}
                      inspect={inspect}
                      showShared={() => setSharedSlot({ node: key, start: h.time })}
                      hint={setHint}
                      enter={() => {
                        if (drag) setDrag({ ...drag, last: i, to: h.time });
                      }}
                      begin={(e, kind) => begin(e, i, h.time, kind)}
                      activate={(kind, detail) => {
                        // Mouse drags commit on pointerup. Touch and keyboard use click.
                        if (detail === 0 || touch.current) pick(key, h.time, kind);
                      }}
                    />
                  );
                })}
              </div>
            );
          })}
        </div>
        {!rows.length && <EmptyState title="没有匹配的节点" />}
      </div>
      {lastOffset > 0 && (
        <div className="flex items-center gap-2 px-2 pt-1.5">
          <Button variant="ghost" aria-label={`前 ${columns} 小时`} disabled={!first} onClick={() => go(first - columns)}>
            ‹
          </Button>
          <input
            type="range"
            aria-label="浏览预约时段"
            aria-valuetext={visiblePeriod}
            min={0}
            max={lastOffset}
            step={1}
            value={first}
            onChange={(e) => go(e.currentTarget.valueAsNumber)}
            style={{ "--thumb-width": `${(shown.length / hours.length) * 100}%` } as CSSProperties}
            className="credit-time-slider h-7 min-w-0 flex-1 cursor-grab appearance-none text-faint hover:text-accent focus-visible:text-accent active:cursor-grabbing"
          />
          <Button variant="ghost" aria-label={`后 ${columns} 小时`} disabled={first === lastOffset} onClick={() => go(first + columns)}>
            ›
          </Button>
        </div>
      )}
      <div className="flex min-h-10 flex-wrap items-center justify-between gap-1 px-4 py-2 text-[11px] text-muted" aria-live="polite">
        <span>
          {hint ||
            (selected.length
              ? "已选节点共用同一资源类型和时段。再次点击已选格可移除节点。"
              : "点击或拖选半格预约 GPU 或 CPU，整机请在「本次预约」中选择。")}
        </span>
        {selected.length > 0 && !onScreen(period.start) && (
          <button type="button" className="text-accent" onClick={reveal}>
            回到所选时段
          </button>
        )}
      </div>
      {sharedSlot && (
        <SharedBookings
          node={sharedSlot.node}
          start={sharedSlot.start}
          bookings={holds(sharedSlot.node, Math.max(now, sharedSlot.start), sharedSlot.start + HOUR, "whole").filter((b) => isPartial(b.resourceType))}
          close={() => setSharedSlot(undefined)}
          inspect={inspect}
        />
      )}
    </section>
  );
}

function SharedBookings({ node, start, bookings, close, inspect }: {
  node: string;
  start: number;
  bookings: Reservation[];
  close: () => void;
  inspect: (b: Reservation) => void;
}) {
  return (
    <Dialog.Root open onOpenChange={(open) => !open && close()}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-40 bg-black/30" />
        <Dialog.Content className="fixed left-1/2 top-1/2 z-50 flex max-h-[85dvh] w-[min(92vw,440px)] -translate-x-1/2 -translate-y-1/2 flex-col rounded-xl border border-line bg-surface shadow-xl">
          <header className="flex items-start justify-between gap-3 border-b border-line p-4">
            <div className="min-w-0">
              <Dialog.Title className="break-all text-sm font-semibold">{node} · {bookings.length}人部分预约</Dialog.Title>
              <Dialog.Description className="mt-1 text-xs text-muted">{periodText({ start, end: start + HOUR })} · 北京时间</Dialog.Description>
            </div>
            <Dialog.Close asChild><Button>关闭</Button></Dialog.Close>
          </header>
          <ul className="relative divide-y divide-line overflow-y-auto p-2">
            {bookings.map((b) => (
              <li key={b.id}>
                <button
                  type="button"
                  className="flex w-full items-center gap-3 rounded-md px-2 py-3 text-left text-sm hover:bg-sunk focus-visible:ring-2 focus-visible:ring-accent"
                  onClick={() => { close(); inspect(b); }}
                >
                  <span className="min-w-0 flex-1 break-all">{reservationAccount(b)}{b.mine && <span className="ml-1 text-xs text-accent">我</span>}</span>
                  <span className="shrink-0 font-medium tabular-nums">{b.resourceType === "partial-gpu" ? `${b.gpu} 张 GPU` : `${b.cpu} 核 CPU`}</span>
                  <span aria-hidden="true" className="text-muted">›</span>
                </button>
              </li>
            ))}
          </ul>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

// Whole and partial reservations span both halves of the hour.
function HourCell({
  node,
  hour,
  now,
  holds,
  whole,
  chosen,
  disabled,
  inspect,
  showShared,
  hint,
  enter,
  begin,
  activate,
}: {
  node: NodeChoice;
  hour: Hour;
  now: number;
  holds: ReturnType<typeof holdsFor>;
  whole: boolean;
  chosen?: ResourceType;
  disabled: boolean;
  inspect: (b: Reservation) => void;
  showShared: () => void;
  hint: (value: string) => void;
  enter: () => void;
  begin: (event: PointerEvent, kind: ResourceType) => void;
  activate: (kind: ResourceType, detail: number) => void;
}) {
  const key = keyOf(node);
  const from = Math.max(now, hour.time);
  const until = hour.time + HOUR;
  const gpu = holds(key, from, until, "gpu");
  const cpu = holds(key, from, until, "cpu");
  const full = gpu.find(isWhole) ?? cpu.find(isWhole);
  const empty = !gpu.length && !cpu.length;
  const wholeAvailable = whole && node.gpuTotal > 0 && empty;
  const part = (kind: ResourceType, busy: Reservation[]) => {
    const holder = busy.find((r) => r.mine) ?? busy[0];
    const selected = chosen === kind || chosen === "whole";
    const state = holder ? (holder.mine ? "mine" : "held") : selected ? "selected" : windowAt(hour, now);
    const target = wholeAvailable ? "whole" : kind;
    const partial = isPartial(holder?.resourceType);
    const shared = partial && busy.length > 1;
    const label = partial ? "部分预约" : kind === "whole" ? "整机" : kind.toUpperCase();
    const status = holder ? busy.map(reservationAccount).join("、") + " 已预约" : hourLabel(hour, now);
    const action = wholeAvailable && kind !== "whole" ? `${label} · 点选整机` : label;
    const slot = `${key} · ${fmtTime(hour.time).slice(0, 11)}`;
    const cellLabel = partial
      ? `${slot} · ${shared ? busy.length + "人" : ""}部分预约 · ${status}`
      : `${slot} · ${action} · ${credits(price(hour, target))} Credit · ${status}`;
    const note = holder ? busy.map(bookingHint).join("；") : cellLabel;
    return (
      <button
        type="button"
        disabled={disabled || (!permits(node) && !holder)}
        className={`flex min-h-0 flex-1 items-center justify-center gap-0.5 px-0.5 text-[11px] transition-colors hover:ring-1 hover:ring-accent hover:ring-inset focus-visible:ring-2 focus-visible:ring-accent focus-visible:ring-inset disabled:cursor-default ${styles[state]} ${selected && holder ? "ring-2 ring-fail ring-inset" : ""} ${kind === "whole" ? "flex-col" : ""}`}
        title={note}
        aria-label={cellLabel}
        aria-pressed={selected}
        onPointerEnter={() => {
          hint(note);
          enter();
        }}
        onPointerDown={(e) => !holder && begin(e, target)}
        onFocus={() => hint(note)}
        onBlur={() => hint("")}
        onClick={(e) => (shared ? showShared() : holder ? inspect(holder) : activate(target, e.detail))}
      >
        {holder ? (
          <span className="max-w-full truncate">{shared ? `${busy.length}人` : reservationName(holder)}</span>
        ) : selected ? (
          "✓"
        ) : state === "closed" ? (
          "–"
        ) : (
          ""
        )}
        {kind === "whole" && <span className="text-[10px]">{label}</span>}
      </button>
    );
  };
  return (
    <div className="m-[2px] flex h-[49px] min-w-0 flex-col gap-px overflow-hidden rounded-[4px]">
      {gpu.some((b) => isPartial(b.resourceType)) ? (
        part("whole", gpu)
      ) : full || (chosen === "whole" && empty) ? (
        part("whole", full ? [full] : [])
      ) : (
        <>
          {node.gpuTotal > 0 ? (
            part("gpu", gpu)
          ) : (
            <span title="此节点没有 GPU" className="flex flex-1 items-center justify-center bg-paper text-xs text-faint">
              —
            </span>
          )}
          {part("cpu", cpu)}
        </>
      )}
    </div>
  );
}
