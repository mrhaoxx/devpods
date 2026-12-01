// A job's timeline (design 2026-11-30): one bar from its submit to its
// limit's end (or its end) — waited, starting, ran, what is left — the two
// ends' times under it, and how long each part took. A queued job has none:
// its wait picture stands in.
import type { Job } from "../../data/api";
import { dayStart, fmtClock, fmtTime } from "../../lib/reservations";
import { useSecond } from "../../design/Clock";
import { fmtRan, jobEnded, lifeOf, type LifeSegment } from "./jobs";

const WORD: Record<LifeSegment["kind"], string> = { wait: "等待", start: "启动", run: "运行", left: "剩" };
const length = (ms: number) => fmtRan(ms); // exactly, to the second, as a clock: its shape does not change as it runs
const MIN = 1.5; // % of the bar: a minute among hours still shows

const tone = (s: LifeSegment) =>
  s.kind === "wait" ? "bg-idle/50" : s.kind === "start" ? "bg-warm" : s.kind === "left" ? "bg-run/15" : s.failed ? "bg-fail" : "bg-run";

export function JobTimeline({ job, now: given }: { job: Job; now: number }) {
  // a job still going: its parts' lengths run by the second, as its clock does (an ended one's are what they were)
  const live = useSecond();
  const now = jobEnded(job) ? given : live;
  const life = lifeOf(job, now);
  if (!life) return null;
  const at = (t: number) => (dayStart(t) === dayStart(now) ? fmtClock(t) : fmtTime(t)); // not today: its day too
  // started again (after a preemption): what came before its last start holds its earlier runs too
  const word = (s: LifeSegment) => (s.kind === "wait" && (job.attempts ?? 1) > 1 ? "此前" : WORD[s.kind]);
  const span = Math.max(1, life.to - life.from);
  const widths = life.segments.map((s) => Math.max(MIN, ((s.to - s.from) / span) * 100));
  const over = widths.reduce((a, b) => a + b, 0) - 100;
  if (over > 0) widths[widths.indexOf(Math.max(...widths))] -= over; // the widest gives what the narrow took
  const left = life.segments.findIndex((s) => s.kind === "left");
  const nowAt = life.now === undefined ? undefined : left < 0 ? 100 : widths.slice(0, left).reduce((a, b) => a + b, 0);
  const end = life.end ? `${at(life.end.at)} ${life.end.word}` : life.limitAt && life.limitAt > now ? `${at(life.limitAt)} 时限` : undefined;
  return (
    <div role="group" aria-label="时间线">
      <div className="relative" aria-hidden>
        <div className="flex h-2.5 overflow-hidden rounded-sm bg-sunk">
          {life.segments.map((s, i) => (
            <span key={s.kind} className={tone(s)} style={{ width: `${widths[i]}%` }} />
          ))}
        </div>
        {nowAt !== undefined && <span className="absolute -inset-y-1 w-0.5 bg-ink" style={{ left: `calc(${nowAt}% - 1px)` }} />}
      </div>
      <div className="mono mt-0.5 flex justify-between gap-2 text-[11px] text-faint">
        <span>{`${at(life.from)} 提交`}</span>
        {life.now !== undefined && end && <span>{`${at(life.now)} 现在`}</span>}
        <span>{end ?? `${at(life.to)} 现在`}</span>
      </div>
      <div className="mt-0.5 flex flex-wrap gap-x-3 text-[11px] text-muted">
        {life.segments.map((s) => (
          <span key={s.kind} className="inline-flex items-center gap-1">
            <i className={`inline-block size-2 rounded-[2px] ${tone(s)}`} />
            {word(s)} <span className="mono tabular-nums">{length(s.to - s.from)}</span>
          </span>
        ))}
      </div>
    </div>
  );
}
