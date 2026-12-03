// A job's page (design 2026-11-29, top to bottom 2026-11-30): its state, a
// timeline of its life (a waiting job: its wait picture), a row of squares
// per role — one per replica — and each replica's line (where, how, its
// DevPod and SSH), one line of its command, one of what it was given; below,
// for its owner, its output at full width: all replicas together or one,
// chosen there (LogViewer). A job that never ran ends at what it was given.
import { fmtTime } from "../../lib/reservations";
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { ApiFailure, cancelJob, getJob, jobPeerAction, patchJob, resubmitJob, sshCommand, type JobRank } from "../../data/api";
import { LogViewer } from "./LogViewer";
import { PriorityDialog } from "./PriorityDialog";
import { clusterSeg, segCluster } from "../../data/cluster";
import { useMe } from "../../data/queries";
import { useTopic } from "../../data/ws/hooks";
import { LiveMark } from "../../design/LiveMark";
import { JobState } from "./JobState";
import { RankLive } from "./RankRow";
import { Badge } from "../../design/Badge";
import { Button } from "../../design/Button";
import { ConfirmDialog } from "../../design/ConfirmDialog";
import { copyText } from "../../design/Copy";
import { EmptyState } from "../../design/EmptyState";
import { Notice, Select } from "../../design/Form";
import { useNow } from "../../lib/useNow";
import { JobDrawer, type DrawerTab } from "./JobDrawer";
import { fmtHours, jobEnded, sizeText } from "./jobs";
import { JobTimeline } from "./JobTimeline";
import { JobWait } from "./JobWait";
import { machineOf, rankLabel, rankState, rankTone, RoleSquares, settledRanks } from "./RoleSquares";

const failure = (e: unknown) => (e instanceof ApiFailure ? e.body.message : String(e));
const CARD = "min-w-0 rounded-lg border border-line bg-surface p-3";

export function JobPage() {
  const { cluster: seg, id = "" } = useParams();
  const cluster = segCluster(seg);
  const nav = useNavigate();
  const fromAll = useSearchParams()[0].get("from") === "all"; // opened from 全部任务
  const qc = useQueryClient();
  const me = useMe().data;
  const now = useNow(30_000).getTime();
  // the job is its topic's, pushed as it changes; the socket away, it is
  // asked for every 3 s as it always was
  const { fed } = useTopic({ topic: "job", params: { id }, queryKey: ["job", id], enabled: id !== "" });
  const q = useQuery({
    queryKey: ["job", id],
    queryFn: () => getJob(id),
    refetchInterval: (query) => (fed || (query.state.data && jobEnded(query.state.data)) ? false : 3_000),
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
  // the output shown: all replicas together, or one; of which start
  const [shown, setShown] = useState<number | "all">("all");
  const [attemptPick, setAttemptPick] = useState<number | null>(null);
  const [drawer, setDrawer] = useState<DrawerTab | null>(null); // its commands, its record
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
  const waiting = j.phase === "Queued" && !j.held; // its wait picture says its roles and machines
  const spans = (j.ranks ?? []).some((r) => !!r.cluster); // across clusters: each rank says its own

  const ranks = settledRanks(j);
  // a job of roles: a rank is its role's replica; the master's end is the job's
  const masterRole = j.roles?.find((r) => r.master)?.name;
  // a replica of a role that is not the master may be stopped, or started again once it is not running
  const controllable = (r: JobRank) => j.canManage && running && !!masterRole && !!r.role && r.role !== masterRole;
  const act = (r: JobRank, action: "stop" | "restart") => {
    setError("");
    jobPeerAction(j.id, r.role!, r.roleIndex ?? 0, action).then(refresh, (e) => setError(failure(e)));
  };
  const attempts = j.attempts ?? 1;
  const attempt = attemptPick !== null && attemptPick <= attempts ? attemptPick : attempts;
  const rankShown = shown === "all" && ranks.length > 1 ? "all" : shown === "all" ? (ranks[0]?.rank ?? 0) : shown;

  // its command: the master role's (a role without its own: the job's); each role's in the drawer
  const cmdRole = j.roles?.length ? (masterRole ?? j.roles[0].name) : undefined;
  const command = cmdRole ? (j.roles?.find((r) => r.name === cmdRole)?.command ?? j.command) : j.command;
  // what it was given, as facts beside its state
  const facts: [string, string][] = (
    [
      ["规模", sizeText(j)],
      ["集群", j.cluster ?? (j.partition ? `分区 ${j.partition}${j.allowCrossCluster ? "（可跨集群）" : ""}` : "—")],
      ["优先级", `${j.priority}${j.preemptible ? " · ⚡ 可被抢占" : ""}`],
      ["时限", fmtHours(j.timeLimitSeconds * 1000)],
      ["用户", j.owner],
      ["来源", j.source ? (j.source.devpod ? `DevPod ${j.source.devpod}` : `配置 ${j.source.config ?? ""}`) : ""],
      ["被停时", j.requeue === false ? "直接结束" : "重新排队"],
      ["命令结束后", j.keep ? "保留 DevPod（取消任务或到时限才结束）" : ""],
      ["提交于", fmtTime(j.submitted)],
    ] as [string, string][]
  ).filter(([, v]) => v !== "");
  const startsSaid = [attempts > 1 ? `启动 ${attempts} 次` : "", j.preemptions ? `被抢占 ${j.preemptions} 次` : ""].filter(Boolean);

  // a replica in words: where, how it is, its DevPod and SSH while it runs, stopped or started again
  const rankLine = (r: JobRank) => {
    const where = r.cluster ?? j.cluster ?? cluster; // a job across clusters: the rank's own
    const up = running && r.phase !== "Succeeded" && r.phase !== "Failed";
    return (
      <li key={r.rank} aria-label={rankLabel(r)} className="flex min-w-0 flex-col gap-1.5 rounded-md border border-line bg-surface px-3 py-2 text-xs">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="mono text-[13px] font-semibold">{rankLabel(r)}</span>
          <Badge>{machineOf(r, spans)}</Badge>
          <span className="flex-1" />
          <Badge tone={rankTone(r)}>{rankState(r)}</Badge>
          {r.exitCode !== undefined && <Badge tone={r.exitCode ? "fail" : "neutral"}>{`退出码 ${r.exitCode}`}</Badge>}
        </div>
        {up && j.canManage && r.devpod && <RankLive cluster={where} devpod={r.devpod} />}
        {(r.restarts || r.want || (up && j.canManage && r.devpod) || (controllable(r) && !r.want)) && (
          <div className="flex flex-wrap items-center gap-1.5">
            {up && j.canManage && r.devpod && (
              <>
                <Link to={`/devpods/${clusterSeg(where)}/${r.devpod}`} className="mono min-w-0 truncate text-accent hover:underline" title="这一台的 DevPod">
                  {r.devpod}
                </Link>
                <span className="flex-1" />
                {me && (
                  <Button onClick={() => void copyText(sshCommand(me, j.owner, r.devpod!, where))} title={sshCommand(me, j.owner, r.devpod!, where)}>
                    复制 SSH
                  </Button>
                )}
              </>
            )}
            {r.restarts ? <span className="text-muted">{`重启 ${r.restarts} 次`}</span> : null}
            {r.want && <span className="text-muted">{`（已要求${r.want === "stop" ? "停止" : "重启"}）`}</span>}
            {controllable(r) &&
              !r.want &&
              (r.phase === "Running" ? (
                <Button onClick={() => act(r, "stop")} title="停掉这个副本；任务继续">
                  停止
                </Button>
              ) : (
                ["Succeeded", "Failed", "Stopped", "Lost"].includes(r.phase ?? "") && (
                  <Button onClick={() => act(r, "restart")} title="在原来的机器上，用原来的资源和命令再启动一次">
                    重启
                  </Button>
                )
              ))}
          </div>
        )}
      </li>
    );
  };

  return (
    <div className="relative flex h-full min-h-0 flex-col overflow-auto">
      <header className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2">
        <Link to={fromAll ? "/admin/queue" : "/queue"} className="text-xs text-accent hover:underline">
          {fromAll ? "← 全部任务" : "← 我的任务"}
        </Link>
        <h2 className="mono text-base font-semibold">{`${j.id}${j.title ? ` · ${j.title}` : ""}`}</h2>
        {j.cluster && <Badge>{j.cluster}</Badge>}
        {j.partition && <Badge title="提交到分区：去其中先有空位的集群">{`分区 ${j.partition}${j.allowCrossCluster ? "（可跨集群）" : ""}`}</Badge>}
        <span className="flex-1" />
        <LiveMark fed={fed} />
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
      <div className="grid shrink-0 gap-3 border-b border-line bg-paper p-3 lg:grid-cols-[minmax(0,1fr)_340px]">
        <section className={`${CARD} flex flex-col justify-center gap-4`}>
          <JobState job={j} now={now} also={startsSaid} />
          {waiting ? <JobWait job={j} /> : <JobTimeline job={j} now={now} />}
        </section>
        <section aria-label="概要" className={CARD}>
          <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1.5 text-xs">
            {facts.map(([k, v]) => (
              <div key={k} className="contents">
                <dt className="text-muted">{k}</dt>
                <dd className="min-w-0 truncate" title={v}>
                  {v}
                </dd>
              </div>
            ))}
          </dl>
          {me?.features.audit && (
            <button type="button" onClick={() => setDrawer("history")} className="mt-2 text-xs text-accent hover:underline">
              记录 ›
            </button>
          )}
        </section>
        {(!waiting || ranks.length > 0) && (
          <section className={`${CARD} lg:col-span-2`}>
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
              <h3 className="text-xs font-semibold">各台</h3>
              {!waiting && <RoleSquares job={j} />}
            </div>
            {ranks.length > 0 && (
              <ul aria-label="各台" className="mt-2 grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
                {ranks.map(rankLine)}
              </ul>
            )}
          </section>
        )}
        {command && (
          <section className={`${CARD} lg:col-span-2`}>
            <div className="mb-1.5 flex items-center gap-2">
              <h3 className="text-xs font-semibold">命令</h3>
              {cmdRole && <span className="mono text-xs text-muted">{cmdRole}</span>}
              <span className="flex-1" />
              <button type="button" onClick={() => setDrawer("command")} className="shrink-0 text-xs text-accent hover:underline">
                全文 ›
              </button>
            </div>
            <div aria-label="命令" className="mono min-w-0 rounded-md bg-sunk px-3 py-2 text-xs">
              <span className="line-clamp-2 break-all" title={command}>
                {command}
              </span>
            </div>
          </section>
        )}
      </div>
      {ranks.length > 0 &&
        (j.canManage ? (
          <section aria-label="输出" className="flex min-h-[320px] min-w-0 flex-1 flex-col">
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
          </section>
        ) : (
          <p className="px-3 py-2 text-xs text-muted">输出只有任务的主人和管理员能看</p>
        ))}
      <JobDrawer job={j} tab={drawer} history={!!me?.features.audit} onTab={setDrawer} onClose={() => setDrawer(null)} />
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
