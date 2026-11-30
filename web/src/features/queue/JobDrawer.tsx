// A job's commands and its record (design 2026-11-30), in a side drawer:
// 命令 — each role's, one flag per line for reading (a script as written),
// copied as submitted —
// and 记录, what was done to the job (when the console keeps a history).
import { getJobHistory, type Job } from "../../data/api";
import { Button } from "../../design/Button";
import { copyText } from "../../design/Copy";
import { Drawer } from "../../design/Drawer";
import { HistoryList } from "../audit/History";
import { commandText } from "./jobs";

export type DrawerTab = "command" | "history";

export function JobDrawer({ job, tab, history, onTab, onClose }: { job: Job; tab: DrawerTab | null; history: boolean; onTab: (t: DrawerTab) => void; onClose: () => void }) {
  // each role's command (a role without its own: the job's); a job without roles, its one
  const blocks = (job.roles?.length ? job.roles.map((r) => ({ role: r.name, master: !!r.master, cmd: r.command ?? job.command })) : [{ role: "", master: false, cmd: job.command }]).filter(
    (b): b is { role: string; master: boolean; cmd: string } => !!b.cmd,
  );
  const tabs = [...(blocks.length ? ([["command", "命令"]] as const) : []), ...(history ? ([["history", "记录"]] as const) : [])];
  return (
    <Drawer
      open={tab !== null}
      onOpenChange={(open) => !open && onClose()}
      title={
        <span role="radiogroup" aria-label="看什么" className="inline-flex rounded-md border border-line bg-sunk p-0.5 text-xs font-normal">
          {tabs.map(([id, label]) => (
            <button
              key={id}
              type="button"
              role="radio"
              aria-checked={tab === id}
              onClick={() => onTab(id)}
              className={`rounded px-2.5 py-0.5 ${tab === id ? "bg-surface font-medium shadow-sm" : "text-muted hover:text-ink"}`}
            >
              {label}
            </button>
          ))}
        </span>
      }
    >
      {tab === "history" ? (
        <HistoryList queryKey={["job-history", job.id]} load={(cursor) => getJobHistory(job.id, cursor)} />
      ) : (
        <div className="space-y-4 text-xs">
          {blocks.map((b) => (
            <div key={b.role || "job"}>
              <div className="mb-1 flex items-center gap-2">
                {b.role && <span className="mono">{b.role}</span>}
                {b.master && <span className="text-[11px] text-muted">主</span>}
                <span className="flex-1" />
                <Button aria-label={b.role ? `复制 ${b.role} 的命令` : "复制命令"} onClick={() => void copyText(b.cmd)}>
                  复制
                </Button>
              </div>
              <pre aria-label={b.role ? `${b.role} 的命令` : "命令全文"} className="mono relative overflow-x-auto rounded-md bg-sunk p-2 text-[11.5px] leading-relaxed">
                {commandText(b.cmd)}
              </pre>
            </div>
          ))}
          {job.workdir && (
            <div className="text-muted">
              工作目录 <span className="mono text-ink">{job.workdir}</span>
            </div>
          )}
        </div>
      )}
    </Drawer>
  );
}
