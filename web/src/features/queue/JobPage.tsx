// A job's page (design 2026-11-29): its facts and its ranks on the left —
// the machine and DevPod of each, how each ended, the SSH login of a
// running one — and, for its owner, its output beside them, taking the
// rest of the page: all ranks together or one (LogViewer).
import { Fragment, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { ApiFailure, cancelJob, getJob, getJobHistory, jobPeerAction, patchJob, resubmitJob, sshCommand, type JobRank } from "../../data/api";
import { LogViewer } from "./LogViewer";
import { PriorityDialog } from "./PriorityDialog";
import { clusterSeg, segCluster } from "../../data/cluster";
import { useMe } from "../../data/queries";
import { HistoryList } from "../audit/History";
import { Button } from "../../design/Button";
import { ConfirmDialog } from "../../design/ConfirmDialog";
import { copyText } from "../../design/Copy";
import { EmptyState } from "../../design/EmptyState";
import { Notice, Select } from "../../design/Form";
import { phaseLabel } from "../../design/StatusDot";
import { fmtTime } from "../../lib/reservations";
import { useNow } from "../../lib/useNow";
import { fmtHours, jobEnded, sizeText, stateText } from "./jobs";

const failure = (e: unknown) => (e instanceof ApiFailure ? e.body.message : String(e));

export function JobPage() {
  const { cluster: seg, id = "" } = useParams();
  const cluster = segCluster(seg);
  const nav = useNavigate();
  const fromAll = useSearchParams()[0].get("from") === "all"; // opened from 全部任务
  const qc = useQueryClient();
  const me = useMe().data;
  const now = useNow(30_000).getTime();
  const q = useQuery({
    queryKey: ["job", id],
    queryFn: () => getJob(id),
    refetchInterval: (query) => (query.state.data && jobEnded(query.state.data) ? false : 3_000),
  });
  const [confirming, setConfirming] = useState(false);
  const [error, setError] = useState("");
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["job", id] });
    void qc.invalidateQueries({ queryKey: ["jobs"] });
  };
  const cancel = useMutation({ mutationFn: () => cancelJob(id), onSuccess: refresh, onError: (e) => setError(failure(e)) });
  const hold = useMutation({ mutationFn: (held: boolean) => patchJob(id, { held }), onSuccess: refresh, onError: (e) => setError(failure(e)) });
  const [prioritizing, setPrioritizing] = useState(false);
  // the output shown: all ranks together, or one; of which start
  const [shown, setShown] = useState<number | "all">("all");
  const [attemptPick, setAttemptPick] = useState<number | null>(null);
  const again = useMutation({
    mutationFn: () => resubmitJob(id),
    onSuccess: (j) => {
      void qc.invalidateQueries({ queryKey: ["jobs"] });
      nav(`/queue/${clusterSeg(j.cluster ?? cluster)}/${j.id}`);
    },
    onError: (e) => setError(failure(e)),
  });

  if (q.isError && !q.data) return <EmptyState tone="error" title="读不到这个任务" hint={failure(q.error)} />;
  const j = q.data;
  if (!j) return <EmptyState title="加载中…" />;
  const ended = jobEnded(j);
  const running = j.phase === "Running" || j.phase === "Starting";
  const spans = (j.ranks ?? []).some((r) => !!r.cluster); // across clusters: each rank says its own
  const meta: [string, string][] = [
    ["规模", sizeText(j) + (j.gpus > 0 ? ` · 每台 ${j.cpus} 核` : "")],
    ["优先级", `${j.priority}${j.preemptible ? " · ⚡ 可被抢占" : ""}`],
    ["被停时", j.requeue === false ? "结束，不再排队" : "重新排队"],
    ["时长上限", fmtHours(j.timeLimitSeconds * 1000)],
    ["提交", fmtTime(j.submitted)],
    ...(j.startedAt ? ([["开始", fmtTime(j.startedAt)]] as [string, string][]) : []),
    ...(j.finishedAt ? ([["结束", fmtTime(j.finishedAt)]] as [string, string][]) : []),
    ...(j.attempts && j.attempts > 1 ? ([["启动", `${j.attempts} 次`]] as [string, string][]) : []),
    ...(j.preemptions ? ([["被抢占", `${j.preemptions} 次`]] as [string, string][]) : []),
  ];

  const ranks = j.ranks ?? [];
  // a job of roles: a rank is its role's replica; the master's end is the job's
  const masterRole = j.roles?.find((r) => r.master)?.name;
  const rankLabel = (r: JobRank) => (r.role ? `${r.role}/${r.roleIndex ?? 0}` : String(r.rank));
  const rankPhase = (r: JobRank) => (r.phase === "Stopped" ? "已停止" : r.phase === "Restarting" ? "重启中" : r.phase === "Lost" ? "已丢失" : r.phase ? phaseLabel(r.phase) : "—");
  // a replica of a role that is not the master may be stopped, or started again once it is not running
  const controllable = (r: JobRank) => j.canManage && running && !!masterRole && !!r.role && r.role !== masterRole;
  const act = (r: JobRank, action: "stop" | "restart") => {
    setError("");
    jobPeerAction(j.id, r.role!, r.roleIndex ?? 0, action).then(refresh, (e) => setError(failure(e)));
  };
  const attempts = j.attempts ?? 1;
  const attempt = attemptPick !== null && attemptPick <= attempts ? attemptPick : attempts;
  const rankShown = shown === "all" && ranks.length > 1 ? "all" : shown === "all" ? (ranks[0]?.rank ?? 0) : shown;

  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2">
        <Link to={fromAll ? "/admin/queue" : "/queue"} className="text-xs text-accent hover:underline">
          {fromAll ? "← 全部任务" : "← 我的任务"}
        </Link>
        <h2 className="mono text-base font-semibold">{`${j.id}${j.title ? ` · ${j.title}` : ""}`}</h2>
        {j.cluster && <span className="rounded border border-line px-1.5 text-[11px] text-muted">{j.cluster}</span>}
        {j.partition && (
          <span className="rounded border border-line px-1.5 text-[11px] text-muted" title="提交到分区：去其中先有空位的集群">
            {`分区 ${j.partition}${j.allowCrossCluster ? "（可跨集群）" : ""}`}
          </span>
        )}
        <span className="text-xs">{stateText(j, now)}</span>
        <span className="flex-1" />
        {j.canManage && !ended && (
          <Button onClick={() => setPrioritizing(true)} title="数字大的先运行；运行中的也可以改（关系到会不会被别的任务挤掉）">
            改优先级…
          </Button>
        )}
        {j.canManage && j.phase === "Queued" && (
          <Button onClick={() => hold.mutate(!j.held)} disabled={hold.isPending} title={j.held ? "回到队列里原来的位置" : "先不参与排队：不占机器，也不挡后面的任务"}>
            {j.held ? "恢复" : "暂停"}
          </Button>
        )}
        {j.canManage && !ended && (
          <Button variant="danger" onClick={() => setConfirming(true)} disabled={cancel.isPending}>
            取消任务
          </Button>
        )}
        {j.canManage && ended && (
          <Button onClick={() => again.mutate()} disabled={again.isPending} title="同样的命令、规模和来源，重新排队">
            重新提交
          </Button>
        )}
      </header>
      {error && (
        <div className="border-b border-line px-3 py-1.5">
          <Notice>{error}</Notice>
        </div>
      )}
      {q.isError && (
        <div className="border-b border-line px-3 py-1.5">
          <Notice tone="warm">刷新失败（{failure(q.error)}），显示的是上次的数据。</Notice>
        </div>
      )}
      <div className="flex min-h-0 flex-1 flex-col lg:flex-row">
        <aside className="relative shrink-0 space-y-3 overflow-auto border-b border-line p-3 text-xs lg:w-[340px] lg:border-b-0 lg:border-r">
          <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
            <dt className="text-muted">用户</dt>
            <dd className="mono">{j.owner}</dd>
            {meta.map(([k, v]) => (
              <div key={k} className="contents">
                <dt className="text-muted">{k}</dt>
                <dd>{v}</dd>
              </div>
            ))}
            {j.source && (
              <>
                <dt className="text-muted">来自</dt>
                <dd className="mono">{j.source.devpod ? `DevPod ${j.source.devpod}` : `配置 ${j.source.config ?? ""}`}</dd>
              </>
            )}
            {j.command && (
              <>
                <dt className="text-muted">命令</dt>
                <dd className="mono whitespace-pre-wrap break-all">{j.command}</dd>
              </>
            )}
            {j.workdir && (
              <>
                <dt className="text-muted">工作目录</dt>
                <dd className="mono break-all">{j.workdir}</dd>
              </>
            )}
          </dl>
          {j.roles && j.roles.length > 0 && (
            <div>
              <div className="mb-1 text-muted">角色</div>
              <ul aria-label="角色" className="mono space-y-0.5">
                {j.roles.map((r) => (
                  <li key={r.name}>
                    {`${r.name} ×${r.replicas}`}
                    <span className="text-muted">{`${r.gpus ? `  ${r.gpus} 卡` : ""}  ${r.cpus} 核${r.master ? "  主" : ""}`}</span>
                    {r.command && <div className="break-all text-muted">{r.command}</div>}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {ranks.length > 0 && (
            <div>
              <div className="mb-1 text-muted">各台{j.canManage && ranks.length > 1 ? "（点一台只看它的输出）" : ""}</div>
              <table aria-label="各台" className="w-full">
                <thead className="sr-only">
                  <tr>
                    <th>序号</th>
                    {spans && <th>集群</th>}
                    <th>机器</th>
                    <th>状态</th>
                    <th>退出码</th>
                  </tr>
                </thead>
                <tbody>
                  {ranks.map((r) => {
                    const up = running && r.phase !== "Succeeded" && r.phase !== "Failed";
                    const where = r.cluster ?? j.cluster ?? cluster; // a job across clusters: the rank's own
                    const failed = r.phase === "Failed" || (r.exitCode !== undefined && r.exitCode !== 0);
                    const pick = () => j.canManage && setShown(r.rank);
                    const tone = `${j.canManage ? "cursor-pointer" : ""} ${rankShown === r.rank ? "bg-accent-soft" : "hover:bg-sunk"}`;
                    const links = up && j.canManage && !!r.devpod;
                    return (
                      <Fragment key={r.rank}>
                        <tr onClick={pick} aria-selected={rankShown === r.rank} className={`border-t border-line ${tone}`}>
                          <td className="mono py-1 pr-2 pl-1 whitespace-nowrap">
                            {rankLabel(r)}
                            {r.role && r.role === masterRole && (
                              <span title="主角色：它的副本都结束，任务就结束" className="ml-1 text-[11px] text-muted">
                                主
                              </span>
                            )}
                          </td>
                          {spans && <td className="mono py-1 pr-2">{r.cluster ?? "—"}</td>}
                          <td className="mono py-1 pr-2 break-all">{r.node ?? "—"}</td>
                          <td className={`py-1 pr-2 whitespace-nowrap ${failed ? "text-fail" : "text-muted"}`}>
                            {rankPhase(r)}
                            {r.want ? `（已要求${r.want === "stop" ? "停止" : "重启"}）` : ""}
                            {r.restarts ? ` · 重启 ${r.restarts} 次` : ""}
                          </td>
                          <td className={`mono py-1 pr-1 text-right ${failed ? "text-fail" : ""}`}>{r.exitCode ?? "—"}</td>
                        </tr>
                        {controllable(r) && !r.want && (
                          <tr className={tone} onClick={pick}>
                            <td />
                            <td colSpan={spans ? 4 : 3} className="pb-1.5" onClick={(e) => e.stopPropagation()}>
                              {r.phase === "Running" ? (
                                <Button onClick={() => act(r, "stop")} title="停掉这个副本；任务继续">
                                  停止
                                </Button>
                              ) : (
                                ["Succeeded", "Failed", "Stopped", "Lost"].includes(r.phase ?? "") && (
                                  <Button onClick={() => act(r, "restart")} title="在原来的机器上，用原来的资源和命令再启动一次">
                                    重启
                                  </Button>
                                )
                              )}
                            </td>
                          </tr>
                        )}
                        {links && (
                          // a running rank's DevPod and its SSH login, on a line of their own
                          <tr className={tone} onClick={pick}>
                            <td />
                            <td colSpan={spans ? 4 : 3} className="pb-1.5" onClick={(e) => e.stopPropagation()}>
                              <span className="flex flex-wrap items-center gap-2">
                                <Link to={`/devpods/${clusterSeg(where)}/${r.devpod}`} className="mono text-accent hover:underline" title="这一台的 DevPod">
                                  {r.devpod}
                                </Link>
                                {me && (
                                  <Button onClick={() => void copyText(sshCommand(me, j.owner, r.devpod!, where))} title={sshCommand(me, j.owner, r.devpod!, where)}>
                                    复制 SSH
                                  </Button>
                                )}
                              </span>
                            </td>
                          </tr>
                        )}
                      </Fragment>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {me?.features.audit && (
            <details>
              <summary className="cursor-pointer text-muted">记录</summary>
              <div className="mt-1">
                <HistoryList queryKey={["job-history", j.id]} load={(cursor) => getJobHistory(j.id, cursor)} />
              </div>
            </details>
          )}
        </aside>
        <section aria-label="输出" className="flex min-h-[320px] min-w-0 flex-1 flex-col">
          {!j.canManage ? (
            <EmptyState title="只有任务的主人和管理员能看它的输出" />
          ) : ranks.length === 0 ? (
            <EmptyState title="还没有输出" hint={ended ? "这个任务没有运行过。" : "任务开始运行后，输出会显示在这里。"} />
          ) : (
            <>
              <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-1.5 text-xs">
                <span className="font-medium">输出</span>
                {ranks.length > 1 && (
                  <div role="radiogroup" aria-label="看哪一台" className="inline-flex flex-wrap rounded-md border border-line bg-sunk p-0.5">
                    {(["all", ...ranks.map((r) => r.rank)] as (number | "all")[]).map((r) => (
                      <button
                        key={r}
                        type="button"
                        role="radio"
                        aria-checked={rankShown === r}
                        onClick={() => setShown(r)}
                        className={`rounded px-2 py-0.5 ${rankShown === r ? "bg-surface font-medium shadow-sm" : "text-muted hover:text-ink"}`}
                      >
                        {r === "all" ? "全部台" : rankLabel(ranks.find((x) => x.rank === r) ?? { rank: r })}
                      </button>
                    ))}
                  </div>
                )}
                {attempts > 1 && (
                  <Select aria-label="看第几次" value={String(attempt)} onChange={(e) => setAttemptPick(Number(e.target.value))} className="!h-7 !w-auto text-xs">
                    {Array.from({ length: attempts }, (_, i) => attempts - i).map((n) => (
                      <option key={n} value={n}>
                        {n === attempts ? `第 ${n} 次（最近）` : `第 ${n} 次`}
                      </option>
                    ))}
                  </Select>
                )}
              </div>
              <div className="min-h-0 flex-1">
                <LogViewer job={j} rank={rankShown} attempt={attempt} />
              </div>
            </>
          )}
        </section>
      </div>
      {prioritizing && (
        <PriorityDialog
          title={`任务 ${j.id} 的优先级`}
          current={j.priority}
          cluster={j.cluster}
          onSubmit={async (priority) => {
            await patchJob(id, { priority });
            refresh();
          }}
          onClose={() => setPrioritizing(false)}
        />
      )}
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={`取消任务 ${j.id}？`}
        confirmLabel="取消任务"
        danger
        onConfirm={() => {
          setConfirming(false);
          cancel.mutate();
        }}
      >
        {running ? "正在运行的各台会被停下，输出会保留。" : "它会离开队列。"}
      </ConfirmDialog>
    </div>
  );
}
