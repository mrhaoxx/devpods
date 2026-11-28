// 任务 (design 2026-11-29): my jobs — those in progress, those ended (a
// page at a time), and, read only, the line in the clusters I am shown.
// Everyone's jobs are the admins' page (管理 › 任务).
import { useMemo, useState } from "react";
import { keepPreviousData, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useNavigate, useSearchParams } from "react-router-dom";
import { searchJobs, type Job, type JobState } from "../../data/api";
import { clusterSeg } from "../../data/cluster";
import { useClusterFilter } from "../../data/clusterFilter";
import { useMe } from "../../data/queries";
import { Button } from "../../design/Button";
import { Chip } from "../../design/Chip";
import { DataTable } from "../../design/DataTable";
import { EmptyState } from "../../design/EmptyState";
import { Input, Notice } from "../../design/Form";
import { useNow } from "../../lib/useNow";
import { endOf } from "../audit/common";
import { FreeCards } from "./FreeCards";
import { failure, inLine, isDevPod, rowId, useJobTable, type JobColumn } from "./jobTable";
import { SubmitDialog } from "./SubmitDialog";

type Tab = "active" | "ended" | "line";
const ENDED: JobState[] = ["Succeeded", "Failed", "TimedOut", "Cancelled"];
const NO_SORT: [] = []; // the lists are in the line's order, then the last ended first
const sum = (c: Partial<Record<string, number>> | undefined, keys: string[]) => keys.reduce((n, k) => n + (c?.[k] ?? 0), 0);

export function QueuePage() {
  const [params, setParams] = useSearchParams();
  const tab: Tab = params.get("tab") === "ended" ? "ended" : params.get("tab") === "line" ? "line" : "active";
  const q = params.get("q") ?? "";
  const set = (keys: Record<string, string>) =>
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        for (const [k, v] of Object.entries(keys)) {
          if (v) next.set(k, v);
          else next.delete(k);
        }
        return next;
      },
      { replace: true },
    );
  const navigate = useNavigate();
  const [submitting, setSubmitting] = useState(false);
  const [actionError, setActionError] = useState("");
  const now = useNow(30_000).getTime();
  const cluster = useClusterFilter().filter || undefined; // the top bar's choice
  const kept = !!useMe().data?.features.audit; // ended jobs are kept (and paged) in the audit store

  // mine in progress (and the counts of all my states), live
  const active = useQuery({
    queryKey: ["jobs", "mine", "active", q, cluster],
    queryFn: () => searchJobs({ mine: true, states: ["active"], q, cluster }),
    refetchInterval: 5_000,
    placeholderData: keepPreviousData,
  });
  // mine ended, a page at a time
  const past = useInfiniteQuery({
    queryKey: ["jobs", "mine", "ended", q, cluster],
    queryFn: ({ pageParam }) => searchJobs({ mine: true, states: ENDED, q, cluster, cursor: pageParam || undefined }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
    enabled: tab === "ended",
  });
  // the line, as everyone shown these clusters sees it
  const line = useQuery({
    queryKey: ["jobs", "line", cluster],
    queryFn: () => searchJobs({ states: ["active"], cluster }),
    refetchInterval: 5_000,
    placeholderData: keepPreviousData,
    enabled: tab === "line",
  });

  const rows = useMemo((): Job[] => {
    if (tab === "ended") return past.data?.pages.flatMap((p) => p.items) ?? [];
    const d = tab === "line" ? line.data : active.data;
    return inLine(d?.items ?? [], d?.devpods);
  }, [tab, active.data, past.data, line.data]);

  // the ended are in the order they ended: that is the time shown
  const cols: JobColumn[] =
    tab === "line"
      ? ["position", "job", "owner", "state", "cluster", "size", "priority", "limit"]
      : ["job", "state", "where", "size", "priority", "limit", tab === "ended" ? "finished" : "submitted", "actions"];
  const table = useJobTable({ columns: cols, now, readOnly: tab === "line", onError: setActionError });
  const cur = tab === "ended" ? past : tab === "line" ? line : active;
  const loaded = tab === "ended" ? !!past.data : tab === "line" ? !!line.data : !!active.data;
  const counts = active.data?.counts;
  // a row opens what it is: my job, my DevPod in line; another's in the line does not open
  const opens = (j: Job) => (isDevPod(j) ? !!j.devpod && j.mine : tab !== "line" || j.mine || j.canManage);

  return (
    <div className="flex h-full min-h-0 flex-col">
      <FreeCards />
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2">
        <Chip active={tab === "active"} count={counts ? sum(counts, ["Queued", "Starting", "Running"]) : undefined} onClick={() => set({ tab: "" })}>
          进行中
        </Chip>
        <Chip active={tab === "ended"} count={counts ? sum(counts, ENDED) : undefined} onClick={() => set({ tab: "ended" })}>
          已结束
        </Chip>
        <Chip active={tab === "line"} onClick={() => set({ tab: "line" })}>
          队列
        </Chip>
        {tab !== "line" && <Input aria-label="搜索名称或 ID" placeholder="搜索名称或 ID" value={q} onChange={(e) => set({ q: e.target.value })} className="!h-7 !w-44 text-xs" />}
        {tab === "line" && <span className="text-xs text-muted">所有人正在排队和运行的任务，按队列的顺序；只能看。</span>}
        <span className="flex-1" />
        <Button variant="primary" onClick={() => setSubmitting(true)}>
          提交任务…
        </Button>
      </div>
      {tab === "ended" && !kept && <p className="border-b border-line px-3 py-1.5 text-[11px] text-muted">这个控制台没有保留历史任务：这里只有刚结束、还在集群里的任务。</p>}
      {actionError && (
        <div className="border-b border-line px-3 py-1.5">
          <Notice>{actionError}</Notice>
        </div>
      )}
      {cur.isError && loaded && (
        <div className="border-b border-line px-3 py-1.5">
          <Notice tone="warm">刷新失败（{failure(cur.error)}），显示的是上次的数据。</Notice>
        </div>
      )}
      {cur.isError && !loaded ? (
        <EmptyState tone="error" title="任务列表不可用" hint={failure(cur.error)} />
      ) : (
        <DataTable<Job>
          fill
          storageKey={`queue-${tab}`}
          label={tab === "line" ? "队列" : "我的任务"}
          data={rows}
          columns={table.columns}
          getRowId={rowId}
          sorting={NO_SORT}
          onSortingChange={() => {}}
          onEnd={tab === "ended" ? endOf(past) : undefined}
          selectable={tab !== "line"}
          canSelect={table.manageable}
          bulkBar={(picked, clear) =>
            table.bulkActions(picked, clear).map((a) => (
              <Button key={a.label} variant={a.danger ? "danger" : undefined} disabled={a.disabled} onClick={a.onSelect}>
                {a.label}
              </Button>
            ))
          }
          rowMenu={(picked, bulk, clear) => (bulk ? table.bulkActions(picked, clear) : table.rowActions(picked[0]))}
          empty={
            <EmptyState
              title={cur.isLoading ? "加载中…" : q ? "没有找到任务" : tab === "ended" ? "还没有结束的任务" : tab === "line" ? "队列是空的" : "没有进行中的任务"}
              hint={cur.isLoading || q || tab !== "active" ? undefined : "点「提交任务…」，或在 DevPod 里运行 dp job submit。"}
            />
          }
          onRowClick={(j) => {
            if (!opens(j)) return;
            if (isDevPod(j)) navigate(`/devpods/${clusterSeg(j.cluster)}/${j.devpod}`);
            else navigate(`/queue/${clusterSeg(j.cluster)}/${j.id}`);
          }}
        />
      )}
      {submitting && <SubmitDialog onClose={() => setSubmitting(false)} />}
      {table.dialogs}
    </div>
  );
}
