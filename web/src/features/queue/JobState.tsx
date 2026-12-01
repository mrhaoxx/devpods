// A job's state, first and largest (design 2026-12-01). Running: its dot,
// how long it has run — a clock that runs — and what is left of its limit
// (the bar of its life is the timeline beneath). Waiting: its place large, a countdown to its expected start,
// why it waits. Ended: how, and how long it ran; nothing on it moves.
import type { Job } from "../../data/api";
import { Badge } from "../../design/Badge";
import { Countdown, Elapsed, fmtClockSpan } from "../../design/Clock";
import { fmtHours, jobEnded, stateParts } from "./jobs";

export function JobState({ job: j, now, also }: { job: Job; now: number; also?: string[] }) {
  const state = stateParts(j, now, j.phase === "Queued" && j.reason === "capacity");
  const running = j.phase === "Running" || j.phase === "Starting";
  const since = j.attemptAt ?? j.startedAt;
  const said = also?.length ? <span className="text-xs text-muted">{also.join(" · ")}</span> : null;

  if (running && since) {
    const end = new Date(Date.parse(since) + j.timeLimitSeconds * 1000).toISOString();
    return (
      <div role="group" aria-label="状态" className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
        <span className={`inline-flex items-center gap-2.5 text-2xl font-bold ${j.phase === "Starting" ? "text-warm" : "text-run"}`}>
          <span aria-hidden="true" className={`inline-block size-3 rounded-full ${j.phase === "Starting" ? "run-dot-warm bg-warm" : "run-dot bg-run"}`} />
          {state.word}
        </span>
        <Elapsed since={since} className="text-2xl font-semibold" />
        <span className="text-sm text-muted">
          {`时限 ${fmtHours(j.timeLimitSeconds * 1000)}，还剩 `}
          <Countdown until={end} done="0:00" className="text-ink" />
        </span>
        {said}
      </div>
    );
  }
  if (j.phase === "Queued" && !j.held) {
    return (
      <div role="group" aria-label="状态" className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        {j.position ? (
          <span aria-label="排位" className="mono text-3xl font-bold tabular-nums">
            {`#${j.position}`}
          </span>
        ) : null}
        <Badge tone={state.tone} size="md">
          {state.word}
        </Badge>
        {j.expectedStart && (
          <span className="text-sm">
            约 <Countdown until={j.expectedStart} done="片刻" className="font-semibold" /> 后开始
          </span>
        )}
        {/* the one being placed says its place and expected start above already; why it waits is its picture beneath */}
        {state.detail && !(j.reason === "capacity" && j.position) && <span className="text-sm text-muted">{state.detail}</span>}
        {said}
      </div>
    );
  }
  const ran = jobEnded(j) && since && j.finishedAt ? (Date.parse(j.finishedAt) - Date.parse(since)) / 1000 : undefined;
  return (
    <div role="group" aria-label="状态" className="flex flex-wrap items-center gap-x-2 gap-y-1">
      <Badge tone={state.tone} size="md">
        {state.word}
      </Badge>
      {state.detail && <span className="text-sm">{state.detail}</span>}
      {ran !== undefined && ran >= 0 && <span className="mono text-sm text-muted tabular-nums">{`用时 ${fmtClockSpan(ran)}`}</span>}
      {said}
    </div>
  );
}
