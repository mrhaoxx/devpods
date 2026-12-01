// Clocks that run (design 2026-12-01): how long something has gone on, how
// long until something, the share of a limit gone — by the second, by the
// console's clock (the socket says how far this machine's is from it).
// One ticker for all of them; a second passing re-renders the clocks and
// nothing that holds them. Figures are tabular: nothing shifts as they run.
import { useSyncExternalStore } from "react";
import { useServerNow } from "../data/ws/hooks";

const listeners = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;
let beat = 0;

function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  if (timer === undefined)
    timer = setInterval(() => {
      beat++;
      for (const l of [...listeners]) l();
    }, 1000);
  return () => {
    listeners.delete(fn);
    if (listeners.size === 0 && timer !== undefined) {
      clearInterval(timer);
      timer = undefined;
    }
  };
}

/** useSecond re-renders its component each second and gives the console's time (ms). */
export function useSecond(): number {
  const now = useServerNow();
  useSyncExternalStore(subscribe, () => beat);
  return now();
}

/** fmtClockSpan: seconds as a running clock — 59 → "0:59", 3725 → "1:02:05". */
export function fmtClockSpan(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const two = (n: number) => String(n).padStart(2, "0");
  return h > 0 ? `${h}:${two(m)}:${two(s % 60)}` : `${m}:${two(s % 60)}`;
}

const clock = "mono tabular-nums";

/** Elapsed: how long since `since` (ISO), running. */
export function Elapsed({ since, className = "" }: { since: string; className?: string }) {
  const now = useSecond();
  return (
    <span role="timer" className={`${clock} ${className}`}>
      {fmtClockSpan((now - Date.parse(since)) / 1000)}
    </span>
  );
}

/** Countdown: how long until `until` (ISO), running down; at or past it, `done`. */
export function Countdown({ until, className = "", done = "0:00" }: { until: string; className?: string; done?: string }) {
  const now = useSecond();
  const left = (Date.parse(until) - now) / 1000;
  return (
    <span role="timer" className={`${clock} ${className}`}>
      {left > 0 ? fmtClockSpan(Math.ceil(left)) : done}
    </span>
  );
}

/** LimitBar: the share of [since, since + limitSeconds] gone, moving each second. */
export function LimitBar({ since, limitSeconds, className = "" }: { since: string; limitSeconds: number; className?: string }) {
  const now = useSecond();
  const gone = limitSeconds > 0 ? Math.min(100, Math.max(0, ((now - Date.parse(since)) / 1000 / limitSeconds) * 100)) : 0;
  return (
    <span
      role="progressbar"
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(gone)}
      className={`block h-1 overflow-hidden rounded-sm bg-sunk ${className}`}
    >
      <span className="limit-fill block h-full rounded-sm bg-run" style={{ width: `${gone}%` }} />
    </span>
  );
}
