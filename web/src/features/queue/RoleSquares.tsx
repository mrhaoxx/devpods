// A job's replicas (design 2026-11-30): a row per role — its name, 主 for
// the master, its ask — and a square per replica coloured by its state, the
// machine named beside it while the role has few. To look at: each
// replica's line under the roles says the rest.
import type { Job, JobRank } from "../../data/api";
import type { Tone } from "../../design/Badge";
import { phaseLabel } from "../../design/StatusDot";
import { askText, jobEnded, ranksOf, sizeText } from "./jobs";

const NAMED = 8; // a role with more replicas names its machines only in their labels

export const rankLabel = (r: Pick<JobRank, "rank" | "role" | "roleIndex">) => (r.role ? `${r.role}/${r.roleIndex ?? 0}` : String(r.rank));

export const rankState = (r: JobRank) =>
  r.phase === "Stopped" ? "已停止" : r.phase === "Restarting" ? "重启中" : r.phase === "Lost" ? "已丢失" : r.phase ? phaseLabel(r.phase) : "—";

export const rankFailed = (r: JobRank) => r.phase === "Failed" || (r.exitCode !== undefined && r.exitCode !== 0);

/** rankTone: a replica's state as a badge's tone. */
export const rankTone = (r: JobRank): Tone =>
  rankFailed(r) ? "fail" : r.phase === "Running" ? "run" : r.phase === "Pending" || r.phase === "Restarting" ? "warm" : r.phase === "Succeeded" ? "neutral" : "idle";

const OVER = new Set(["Succeeded", "Failed", "Stopped", "Lost"]);

/** settledRanks: a job's replicas as they stand — an ended job's last seen still going were stopped with it
 * (a record from before the console settled them at the end says them going). */
export const settledRanks = (job: Job): JobRank[] =>
  (job.ranks ?? []).map((r) => (jobEnded(job) && !OVER.has(r.phase ?? "") ? { ...r, phase: "Stopped" } : r));

/** machineOf: where a replica runs — its cluster too when the job's ranks span clusters. */
export const machineOf = (r: JobRank, spans: boolean) => (spans ? `${r.cluster ?? "—"}/${r.node ?? "—"}` : (r.node ?? "—"));

const toneOf = (r: JobRank) => {
  if (rankFailed(r)) return "bg-fail";
  switch (r.phase) {
    case "Running":
      return "bg-run";
    case "Succeeded":
      return "bg-run/40";
    case "Pending":
    case "Restarting":
      return "bg-warm";
    case "Stopped":
    case "Lost":
      return "bg-idle";
  }
  return "border border-line-strong";
};

type Slot = { key: string; label: string; rank?: JobRank };
type Row = { name: string; master: boolean; ask: string; slots: Slot[] };

function rowsOf(job: Job): Row[] {
  const ranks = settledRanks(job);
  if (job.roles?.length)
    return job.roles.map((role) => ({
      name: role.name,
      master: !!role.master,
      ask: askText(role),
      slots: Array.from({ length: role.replicas }, (_, i) => ({
        key: `${role.name}/${i}`,
        label: `${role.name}/${i}`,
        rank: ranks.find((r) => r.role === role.name && (r.roleIndex ?? 0) === i),
      })),
    }));
  const n = Math.max(ranksOf(job), ranks.length);
  const ask = sizeText(job) + (job.gpus > 0 ? ` · 每台 ${job.cpus} 核` : "");
  return [{ name: "任务", master: false, ask, slots: Array.from({ length: n }, (_, i) => ({ key: String(i), label: String(i), rank: ranks.find((r) => r.rank === i) })) }];
}

export function RoleSquares({ job }: { job: Job }) {
  const spans = (job.ranks ?? []).some((r) => !!r.cluster);
  return (
    <ul aria-label="角色" className="grid grid-cols-[auto_auto_auto_1fr] gap-x-2 gap-y-1.5 text-xs">
      {rowsOf(job).map((row) => {
        const named = row.slots.length <= NAMED;
        return (
          <li key={row.name} aria-label={row.name} className="col-span-4 grid grid-cols-subgrid items-center">
            <span className="mono max-w-40 truncate" title={row.name}>
              {row.name}
            </span>
            <span className="text-[11px] text-muted">{row.master ? "主" : ""}</span>
            <span className="max-w-64 truncate text-muted" title={row.ask}>
              {row.ask}
            </span>
            <span className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
              {row.slots.map((s) => {
                const r = s.rank;
                if (!r) return <span key={s.key} role="img" aria-label={`${s.label} · 未开始`} title={`${s.label} · 未开始`} className="inline-block size-3.5 rounded-[3px] border border-line-strong" />;
                const where = machineOf(r, spans);
                const label = `${rankLabel(r)} · ${where} · ${rankState(r)}${r.exitCode !== undefined ? ` · 退出码 ${r.exitCode}` : ""}`;
                const title = `${label}${r.restarts ? ` · 重启 ${r.restarts} 次` : ""}`;
                return (
                  <span key={s.key} className="inline-flex items-center gap-1 px-0.5">
                    <span role="img" aria-label={label} title={title} className={`inline-block size-3.5 rounded-[3px] ${toneOf(r)}`} />
                    {named && (
                      <span aria-hidden className="mono text-[11px] text-muted">
                        {where}
                      </span>
                    )}
                  </span>
                );
              })}
            </span>
          </li>
        );
      })}
    </ul>
  );
}
