// A waiting job's picture (design 2026-11-30): each of its parts' machines
// as squares; for the job the planner is placing, ✓ or ✗, where it would
// go, and when the machines it waits for have room. Little text.
import { useQuery } from "@tanstack/react-query";
import { useTopic } from "../../data/ws/hooks";
import { jobWait, type Job, type WaitHolder, type WaitMachine, type WaitPart, type WaitView } from "../../data/api";
import { fmtClock } from "../../lib/reservations";
import { askText } from "./jobs";
import { MachineSquares } from "./MachineSquares";

const shortModel = (m?: string) => (m ?? "").replace(/^NVIDIA-/, "");
const modelOf = (ms: WaitMachine[]) => [...new Set(ms.map((m) => shortModel(m.model)).filter(Boolean))].join(" / ");
const partName = (p: WaitPart) => p.role || "任务";
const machineKey = (m: WaitMachine) => `${m.cluster ?? ""}/${m.name}`;

function holderText(h: WaitHolder): string {
  const until = h.until ? ` 到 ${fmtClock(h.until)}` : "";
  switch (h.what) {
    case "job":
      return `${h.owner ?? ""} 的任务 ${h.id ?? ""}${until}`;
    case "devpod":
      return `${h.owner ?? ""} 的 DevPod`;
    case "reservation":
      return `${h.owner ?? ""} 预约${h.from ? ` ${fmtClock(h.from)}` : ""}${until}`;
  }
  return `占用${until}`;
}

const squareOf = (p: WaitPart, m: WaitMachine) => {
  const cards = p.gpus > 0;
  const free = cards ? m.gpu : m.cpu;
  const total = cards ? m.gpuTotal : m.cpuTotal;
  const title = [`${m.name} · 空 ${free} / ${total}${cards ? "" : " 核"}`, ...(m.holders ?? []).map(holderText)].join(" · ");
  return { key: machineKey(m), free, total, title, picked: (m.picks ?? 0) > 0 };
};

/** Timeline: the machines a part that does not fit waits for, the soonest room first, at most 4 and the rest as one. */
function Timeline({ title, machines, view, job }: { title: string; machines: WaitMachine[]; view: WaitView; job: Job }) {
  const t = (s?: string) => (s ? Date.parse(s) : Infinity);
  const sorted = [...machines].sort((a, b) => t(a.roomAt) - t(b.roomAt));
  const shown = sorted.slice(0, 4);
  const rest = sorted.slice(4);
  const bars: { key: string; label: string; roomAt?: string }[] = shown.map((m) => ({ key: machineKey(m), label: m.name, roomAt: m.roomAt }));
  if (rest.length) bars.push({ key: "+", label: `+${rest.length}`, roomAt: rest[rest.length - 1].roomAt });
  const start = Date.parse(view.at);
  const marks = [view.expectedStart, ...bars.map((b) => b.roomAt)].filter((s): s is string => !!s).map(Date.parse);
  const latest = marks.length ? Math.max(...marks) : start + job.timeLimitSeconds * 1000;
  const end = Math.min(start + Math.max(3_600_000, (latest - start) * 1.15), Math.max(start + job.timeLimitSeconds * 1000, start + 3_600_000));
  const x = (ms: number) => `${Math.min(100, Math.max(0, ((ms - start) / (end - start)) * 100))}%`;
  return (
    <div role="group" aria-label={`${title} 什么时候有位置`} className="mt-2">
      <div className="text-[11px] text-muted">{title}</div>
      <div className="relative">
        <ul className="space-y-1">
          {bars.map((b) => (
            <li key={b.key} aria-label={b.label} className="grid grid-cols-[56px_1fr] items-center gap-2 text-[11px] text-muted">
              <span className="truncate">{b.label}</span>
              <span className="relative h-2.5 overflow-hidden rounded-sm bg-run/25">
                <span className="absolute inset-y-0 left-0 rounded-sm bg-line" style={{ width: b.roomAt ? x(Date.parse(b.roomAt)) : "100%" }} />
              </span>
            </li>
          ))}
        </ul>
        {view.expectedStart && (
          <span className="pointer-events-none absolute inset-y-0 left-[64px] right-0">
            <span role="img" aria-label={`预计开始 ${fmtClock(view.expectedStart)}`} className="absolute -inset-y-1 w-0.5 bg-accent" style={{ left: x(Date.parse(view.expectedStart)) }} />
          </span>
        )}
      </div>
      <div className="mono ml-[64px] mt-0.5 flex justify-between text-[10px] text-faint">
        <span>{fmtClock(start)}</span>
        <span>{fmtClock((start + end) / 2)}</span>
        <span>{fmtClock(end)}</span>
      </div>
    </div>
  );
}

function Parts({ parts, view, job }: { parts: WaitPart[]; view: WaitView; job: Job }) {
  // the machines each part that does not fit waits for (parts with the same machines: one timeline);
  // one no machine may take has none to wait for
  const waits = new Map<string, { title: string; machines: WaitMachine[] }>();
  for (const p of parts) {
    if (p.fits !== false || !p.machines.length) continue;
    const key = p.machines.map(machineKey).sort().join(",");
    if (!waits.has(key)) waits.set(key, { title: modelOf(p.machines) || "机器", machines: p.machines });
  }
  return (
    <>
      <ul aria-label="角色" className="space-y-1">
        {parts.map((p, i) => (
          <li key={p.role || i} aria-label={partName(p)} className="grid grid-cols-[80px_120px_14px_1fr] items-center gap-2 text-xs">
            <span className="truncate font-medium">{partName(p)}</span>
            <span className="truncate text-muted">{askText(p, modelOf(p.machines))}</span>
            <span>{p.fits === false ? <span className="text-fail">✗</span> : p.fits ? <span className="text-run">✓</span> : null}</span>
            {p.machines.length > 0 ? <MachineSquares label={`${partName(p)} 的机器`} items={p.machines.map((m) => squareOf(p, m))} /> : <span />}
          </li>
        ))}
      </ul>
      {[...waits].map(([key, w]) => (
        <Timeline key={key} title={w.title} machines={w.machines} view={view} job={job} />
      ))}
    </>
  );
}

export function JobWait({ job }: { job: Job }) {
  // its picture is its topic's, pushed as it changes; the socket away, asked for every 10 s
  const { fed } = useTopic({ topic: "job.wait", params: { id: job.id }, queryKey: ["job-wait", job.id] });
  const q = useQuery({ queryKey: ["job-wait", job.id], queryFn: () => jobWait(job.id), refetchInterval: fed ? false : 10_000, retry: false });
  const v = q.data;
  // a failed look (409: it no longer waits) shows nothing — not the last picture
  if (!v || q.isError) return null;
  const several = v.groups.length > 1;
  return (
    <section aria-label="排队情况">
      {v.groups.map((g) => (
        <div key={g.clusters.join("+")} className={several ? "mb-2" : ""}>
          {several && <div className="mb-1 text-[11px] text-muted">{g.clusters.join(" + ")}</div>}
          {g.error ? <div className="text-xs text-muted">{`读不到：${g.error}`}</div> : <Parts parts={g.parts ?? []} view={v} job={job} />}
        </div>
      ))}
    </section>
  );
}
