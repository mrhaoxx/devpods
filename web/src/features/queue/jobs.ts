// How the queue says a job (design 2026-11-26): its size, its time limit,
// where it is and why — in a few words.
import type { Job } from "../../data/api";
import type { Tone } from "../../design/Badge";
import { dayStart, fmtClock, fmtTime } from "../../lib/reservations";

/** fmtHours: a length of time that is set, not running (a time limit), exactly — 24h, 1h30m, 1h0m30s is "1h30s", 40s (days as hours).
 *  One that runs is fmtRan: its shape must not change from second to second. */
export function fmtHours(ms: number): string {
  let s = Math.max(0, Math.floor(ms / 1000));
  const h = Math.floor(s / 3600);
  s -= h * 3600;
  const m = Math.floor(s / 60);
  s -= m * 60;
  return [h && `${h}h`, m && `${m}m`, s && `${s}s`].filter(Boolean).join("") || "0s";
}

/** fmtRan: a length of time that runs, as a clock — 0:42, 21:42, 5:21:42 — exact to the second, its shape steady. */
export function fmtRan(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  const two = (n: number) => String(n).padStart(2, "0");
  const h = Math.floor(s / 3600);
  return h > 0 ? `${h}:${two(Math.floor((s % 3600) / 60))}:${two(s % 60)}` : `${Math.floor(s / 60)}:${two(s % 60)}`;
}

/** ranksOf: how many ranks a job has. */
export const ranksOf = (j: Pick<Job, "nodes" | "tasks">) => (j.tasks && j.tasks > 0 ? j.tasks : j.nodes);

/** askText: a role's ask — "8 卡", "2×8 卡 B300" (model given), "8 核". */
export const askText = (r: { replicas: number; gpus?: number; cpus: number }, model?: string) =>
  `${r.replicas > 1 ? `${r.replicas}×` : ""}${r.gpus ? `${r.gpus} 卡${model ? ` ${model}` : ""}` : `${r.cpus} 核`}`;

/** sizeText: how big a job is, in words — "4 卡" (one rank on one machine), "2 台 · 每台 8 卡" (one rank on each),
 * "2 台 · 每台 2 个任务 · 每个 1 卡", "6 个任务 · 每个 1 卡" (packed); cores for a job without cards; its GPU model after;
 * a job of roles by its roles, "prefill 8 卡 + decode 2×8 卡 + router 8 核" (its own fields are a summary: the largest ask, all the ranks). */
export const sizeText = (j: Pick<Job, "nodes" | "gpus" | "cpus"> & Partial<Pick<Job, "tasks" | "tasksPerNode" | "gpuModel" | "roles">>) => {
  if (j.roles?.length) return j.roles.map((r) => `${r.name} ${askText(r)}`).join(" + ");
  const each = j.gpus > 0 ? `${j.gpus} 卡` : `${j.cpus} 核`;
  const model = j.gpus > 0 && j.gpuModel ? ` · ${j.gpuModel}` : "";
  const ranks = ranksOf(j);
  if (ranks === j.nodes) return (j.nodes === 1 ? each : `${j.nodes} 台 · 每台 ${each}`) + model;
  if (j.nodes > 0) return `${j.nodes} 台 · 每台 ${ranks / j.nodes} 个任务 · 每个 ${each}${model}`;
  return `${ranks} 个任务 · 每个 ${each}${model}`;
};

/** whenText: 今天 14:00, 明天 02:10, or the date and time. */
export function whenText(t: string, now: number): string {
  const day = Math.round((dayStart(Date.parse(t)) - dayStart(now)) / 86_400_000);
  if (day === 0) return `今天 ${fmtClock(t)}`;
  if (day === 1) return `明天 ${fmtClock(t)}`;
  return fmtTime(t);
}

export const jobEnded = (j: Pick<Job, "phase">) => j.phase === "Succeeded" || j.phase === "Failed" || j.phase === "TimedOut" || j.phase === "Cancelled";

export type LifeSegment = { kind: "wait" | "start" | "run" | "left"; from: number; to: number; failed?: boolean };
export type Life = { from: number; to: number; segments: LifeSegment[]; now?: number; end?: { at: number; word: string }; limitAt?: number };

const END_WORDS: Record<string, string> = { Succeeded: "完成", Failed: "失败", TimedOut: "超时", Cancelled: "取消" };

/** lifeOf: a job's timeline (ms since epoch) — waited (submit → its start made), starting (→ it ran), ran (→ its end, or now),
 * and what is left to its limit while it goes; null for a queued job (its wait picture stands in). A console of before
 * says no attempt: its start is when it ran. Each boundary is at least the one before it (a start made again after an
 * earlier run, skewed clocks). */
export function lifeOf(j: Job, now: number): Life | null {
  if (j.phase === "Queued") return null;
  const at = (s?: string) => (s ? Date.parse(s) : undefined);
  const after = (t: number | undefined, floor: number) => (t === undefined ? undefined : Math.max(t, floor));
  const ended = jobEnded(j);
  const going = j.phase === "Starting" || j.phase === "Running";
  const submit = Date.parse(j.submitted);
  const attempt = after(at(j.attemptAt ?? j.startedAt), submit);
  const started = after(at(j.startedAt), attempt ?? submit);
  const endAt = ended ? after(at(j.finishedAt), started ?? attempt ?? submit) : undefined;
  const last = endAt ?? Math.max(now, started ?? attempt ?? submit);
  const limitAt = going && attempt !== undefined ? attempt + j.timeLimitSeconds * 1000 : undefined;
  const segments: LifeSegment[] = [];
  const add = (kind: LifeSegment["kind"], from: number, to: number, failed = false) => {
    if (to > from) segments.push(failed ? { kind, from, to, failed } : { kind, from, to });
  };
  add("wait", submit, attempt ?? last);
  if (attempt !== undefined) add("start", attempt, started ?? last);
  if (started !== undefined) add("run", started, last, j.phase === "Failed" || j.phase === "TimedOut");
  if (limitAt !== undefined) add("left", last, limitAt);
  return {
    from: submit,
    to: Math.max(last, limitAt ?? last),
    segments,
    now: ended ? undefined : now,
    end: endAt !== undefined ? { at: endAt, word: END_WORDS[j.phase] ?? "" } : undefined,
    limitAt,
  };
}

/** commandLines: a command split for display — the program and its first words, then one line per `--flag` and its
 * values; quoted parts, and the lines of a command written on several, stay whole. Display only: copy the command. */
export function commandLines(cmd: string): string[] {
  if (cmd.trimEnd().includes("\n")) return cmd.split("\n").map((l) => l.trimEnd()).filter((l) => l.trim() !== "");
  const tokens: string[] = [];
  let cur = "";
  let quote = "";
  for (const ch of cmd) {
    if (quote) {
      cur += ch;
      if (ch === quote) quote = "";
    } else if (ch === "'" || ch === '"') {
      quote = ch;
      cur += ch;
    } else if (/\s/.test(ch)) {
      if (cur) tokens.push(cur);
      cur = "";
    } else cur += ch;
  }
  if (cur) tokens.push(cur);
  const lines: string[][] = [];
  for (const t of tokens) {
    if (lines.length === 0 || t.startsWith("--")) lines.push([t]);
    else lines[lines.length - 1].push(t);
  }
  return lines.map((l) => l.join(" "));
}

/** commandText: a command to read whole — one written on several lines (a script) as written, one line with a
 * continuation before each `--flag`. Display only: copy the command. */
export function commandText(cmd: string): string {
  const lines = commandLines(cmd);
  return cmd.trimEnd().includes("\n") ? lines.join("\n") : lines.join(" \\\n  ");
}

/** waitLine: the job page's state line for the job being placed — its place and expected start alone (its picture says the rest). */
export function waitLine(j: Job, now: number): string {
  return `○ 等待${j.position ? ` · 排第 ${j.position}` : ""}${j.expectedStart ? ` · 预计 ${whenText(j.expectedStart, now)}` : ""}`;
}

/** stateParts: a job's state as a badge — its word and tone — and the words after it, from stateText
 * (placing: the job being placed says its place and expected start alone, waitLine). */
export function stateParts(j: Job, now: number, placing = false): { word: string; tone: Tone; detail: string } {
  const line = (placing ? waitLine(j, now) : stateText(j, now)).replace(/^[●○⏸]\s*/u, "");
  const m = /^([^\s·（]+)(?:（(.*)）)?(?:\s*·\s*(.*))?$/su.exec(line);
  const tone: Tone =
    j.phase === "Running" || j.phase === "Succeeded" ? "run"
    : j.phase === "Starting" ? "warm"
    : j.phase === "Failed" || j.phase === "TimedOut" ? "fail"
    : j.phase === "Cancelled" || j.held ? "idle"
    : "accent";
  return { word: m?.[1] ?? line, tone, detail: [m?.[2], m?.[3]].filter(Boolean).join(" · ") };
}

/** stateText: where a job is, and why it waits. */
export function stateText(j: Job, now: number): string {
  const d = j.detail ?? {};
  switch (j.phase) {
    case "Running":
    case "Starting": {
      // its time, from its start being made (a console of before: from when it ran)
      const word = j.phase === "Running" ? "● 运行中" : "● 启动中";
      const since = j.attemptAt ?? (j.phase === "Running" ? j.startedAt : undefined);
      if (!since) return word;
      const ran = now - Date.parse(since);
      return `${word} · 已 ${fmtRan(ran)}，最多再 ${fmtRan(j.timeLimitSeconds * 1000 - ran)}`;
    }
    case "Succeeded":
      return "已完成";
    case "Failed":
      if (d.exit) return `失败（退出码 ${d.exit}）`;
      if (j.reason === "rank-stopped") return "失败（有一台被停止）";
      if (j.reason === "gang-timeout") return `失败（几次都没能全部分到机器${d.why ? `：${d.why}` : ""}）`;
      if (j.reason === "image-pull") return `失败（镜像拉不下来${d.why ? `：${d.why}` : ""}）`;
      return "失败";
    case "TimedOut":
      return "超时";
    case "Cancelled":
      return "已取消";
  }
  if (j.held || j.reason === "held") return "⏸ 已暂停 · 恢复后回到原来的位置";
  let why = "等待";
  switch (j.reason) {
    case "capacity":
      if (d.free === undefined && d.freeCPU === undefined)
        // another's: what is free for it is counted over its owner's machines, theirs to know
        why = j.gpus > 0 ? "空闲卡不够" : "空闲核不够";
      else if (d.fit !== undefined && j.roles?.length)
        // a job of roles: how many of its ranks fit, each where its role may go
        why =
          j.gpus > 0
            ? `空闲卡不够（${sizeText(j)}，${ranksOf(j)} 个里只放得下 ${d.fit} 个，共空 ${d.free ?? "?"} 卡）`
            : `空闲核不够（${sizeText(j)}，${ranksOf(j)} 个里只放得下 ${d.fit} 个，共空 ${d.freeCPU ?? "?"} 核）`;
      else if (d.fit !== undefined && j.nodes === 0 && (j.tasks ?? 0) > 0)
        // packed: how many of its ranks fit
        why =
          j.gpus > 0
            ? `空闲卡不够（${sizeText(j)}，只放得下 ${d.fit} 个任务，共空 ${d.free ?? "?"} 卡）`
            : `空闲核不够（${sizeText(j)}，只放得下 ${d.fit} 个任务，共空 ${d.freeCPU ?? "?"} 核）`;
      else if (d.fit !== undefined)
        // how many machines have room for one rank: free cards spread thin show
        why =
          j.gpus > 0
            ? `空闲卡不够（${sizeText(j)}，只有 ${d.fit} 台放得下，共空 ${d.free ?? "?"} 卡）`
            : `空闲核不够（${sizeText(j)}，只有 ${d.fit} 台放得下，共空 ${d.freeCPU ?? "?"} 核）`;
      else why = j.gpus > 0 ? `空闲卡不够（要 ${d.need ?? "?"}，剩 ${d.free ?? "?"}）` : `空闲核不够（要 ${d.needCPU ?? "?"}，剩 ${d.freeCPU ?? "?"}）`;
      break;
    case "behind":
      why = `排在 ${d.head ?? "前面的任务"} 后`;
      break;
    case "quota":
      why = "超出配额";
      break;
    case "preempting":
      why = "正在让出资源";
      break;
    case "never":
      why = "没有机器放得下";
      break;
    case "rules":
      // the scheduler's own words: what its rules about other Pods say
      why = `调度规则不满足（${d.scheduler ?? "没有机器满足它的亲和、反亲和或分布规则"}）`;
      break;
    case "preempted":
      why = "被抢占，重新排队";
      break;
    case "gang-timeout":
      why = "上次没能全部分到机器，重新排队";
      break;
    case "reserved":
      why = "刚有预约占了位置，重新排队";
      break;
  }
  // no space after a full-width bracket: （要 32，剩 18）· 预计 …
  const sep = why.endsWith("）") ? "· " : " · ";
  return `○ 等待 · ${why}${j.expectedStart ? `${sep}预计 ${whenText(j.expectedStart, now)} 前后` : ""}`;
}
