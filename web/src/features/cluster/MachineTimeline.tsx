// A machine's next 12 hours (design 2026-11-30): a row for each holder — a
// job to its limit's end, a DevPod on with no end, a reservation from its
// start to its end — and a row 占用 for what is neither free nor anyone's.
import { Link } from "react-router-dom";
import type { ClusterMachine, MachineHolder } from "../../data/api";
import { clusterSeg } from "../../data/cluster";
import { fmtClock } from "../../lib/reservations";
import { ownerColour, partsOf } from "./cells";

const SPAN = 12 * 3_600_000;
const STEP = 3 * 3_600_000;
const TICKS = SPAN / STEP;
const HATCH = "bg-[repeating-linear-gradient(45deg,var(--color-idle)_0_2px,transparent_2px_5px)]";

const colourOf = (h: MachineHolder) => (h.mine ? "var(--color-run)" : ownerColour(h.owner));
const amountOf = (h: MachineHolder, cards: boolean) => (cards ? (h.gpus > 0 ? `${h.gpus} 卡` : "") : h.cpus > 0 ? `${+h.cpus.toFixed(1)} 核` : "");

export function MachineTimeline({ m, now, admin }: { m: ClusterMachine; now: number; admin: boolean }) {
  const cards = m.gpuTotal > 0;
  const x = (t: number) => Math.min(100, Math.max(0, ((t - now) / SPAN) * 100));
  const busy = partsOf(m).find((p) => p.kind === "busy")?.amount ?? 0;
  // a reservation starting after the window is not on it
  const rows = m.holders.filter((h) => !(h.what === "reservation" && h.from && Date.parse(h.from) >= now + SPAN));
  const bar = (h: MachineHolder) => {
    const from = h.what === "reservation" && h.from ? x(Date.parse(h.from)) : 0;
    const to = h.what === "devpod" || !h.until ? 100 : x(Date.parse(h.until));
    const fade = h.what === "devpod" ? `linear-gradient(90deg, ${colourOf(h)} 80%, transparent)` : colourOf(h);
    return <span className={`absolute inset-y-0 rounded-sm ${h.what === "reservation" ? "opacity-60" : ""}`} style={{ left: `${from}%`, width: `${Math.max(0.5, to - from)}%`, background: fade }} />;
  };
  const what = (h: MachineHolder) => {
    if (h.what === "job")
      return h.id && (h.mine || admin) ? (
        <Link to={`/queue/${clusterSeg(m.cluster)}/${h.id}`} className="mono text-accent hover:underline">
          {h.id}
        </Link>
      ) : (
        <span className="mono">{h.id}</span>
      );
    return <span className="text-muted">{h.what === "devpod" ? "DevPod" : "预约"}</span>;
  };
  return (
    <div className="w-[min(30rem,85vw)] text-xs">
      <div className="mb-2 flex flex-wrap items-baseline gap-x-2">
        <span className="mono font-semibold">{m.name}</span>
        <span className="text-muted">{[m.model, cards ? `空 ${m.gpu}/${m.gpuTotal} 卡` : "", `空 ${+m.cpu.toFixed(1)}/${+m.cpuTotal.toFixed(1)} 核`].filter(Boolean).join(" · ")}</span>
      </div>
      {rows.length === 0 && busy === 0 ? (
        <p className="text-muted">空闲</p>
      ) : (
        <ul className="space-y-1.5">
          {rows.map((h, i) => (
            <li key={i} className="grid grid-cols-[minmax(0,11rem)_1fr] items-center gap-x-3">
              <span className="flex min-w-0 items-center gap-1.5 truncate">
                <i className="inline-block size-2 shrink-0 rounded-[2px]" style={{ background: colourOf(h) }} />
                {what(h)}
                <span>{h.owner}</span>
                <span className="text-faint">{amountOf(h, cards)}</span>
              </span>
              <span className="relative h-2.5 rounded-sm bg-sunk">{bar(h)}</span>
            </li>
          ))}
          {busy > 0 && (
            <li className="grid grid-cols-[minmax(0,11rem)_1fr] items-center gap-x-3">
              <span className="flex items-center gap-1.5">
                <i className={`inline-block size-2 rounded-[2px] ${HATCH}`} />
                <span className="text-muted">占用</span>
                <span className="text-faint">{cards ? `${busy} 卡` : `${+busy.toFixed(1)} 核`}</span>
              </span>
              <span className={`h-2.5 rounded-sm ${HATCH}`} />
            </li>
          )}
        </ul>
      )}
      <div className="mono mt-1 grid grid-cols-[minmax(0,11rem)_1fr] gap-x-3 text-[10.5px] text-faint">
        <span />
        <span className="relative h-3.5">
          {Array.from({ length: TICKS + 1 }, (_, i) => (
            // each at its own mark: the first from it, the last up to it, the rest about it
            <span key={i} className="absolute whitespace-nowrap" style={{ left: `${(i * STEP * 100) / SPAN}%`, transform: i === 0 ? undefined : i === TICKS ? "translateX(-100%)" : "translateX(-50%)" }}>
              {i === 0 ? `${fmtClock(now)} 现在` : fmtClock(now + i * STEP)}
            </span>
          ))}
        </span>
      </div>
    </div>
  );
}
