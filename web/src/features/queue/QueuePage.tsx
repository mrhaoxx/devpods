// 任务 (design 2026-11-29, filters as the DevPod table's 2026-11-30): my
// jobs in one list — those in progress in the line's order, then the
// ended, more as the list scrolls — narrowed by a filter box and the state
// chips, all of it the server's. A waiting job's own page says its place
// and what it waits for; everyone's jobs are the admins' page (管理 › 任务).
import { useEffect, useMemo, useRef, useState } from "react";
import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import { searchJobs, type Job, type JobPage } from "../../data/api";
import { clusterSeg } from "../../data/cluster";
import { useMe } from "../../data/queries";
import { useTopic } from "../../data/ws/hooks";
import { Button } from "../../design/Button";
import { DataTable } from "../../design/DataTable";
import { EmptyState } from "../../design/EmptyState";
import { Notice } from "../../design/Form";
import { useChanged } from "../../lib/useChanged";
import { useNow } from "../../lib/useNow";
import { endOf } from "../audit/common";
import { JobFilterBar } from "./JobFilterBar";
import { useJobFilter, useJobScope } from "./jobFilter";
import { LiveMark } from "../../design/LiveMark";
import { endedIDs, failure, intoFirstPage, isDevPod, listRows, rowId, useJobTable, type JobColumn } from "./jobTable";
import { SubmitDialog } from "./SubmitDialog";

const NO_SORT: [] = []; // in the line's order, then the last ended first
const COLUMNS: JobColumn[] = ["position", "job", "state", "reason", "time", "where", "size", "priority", "limit", "submitted", "actions"];

export function QueuePage() {
  const { text, chips, filter: f, states, setText, setChips } = useJobFilter();
  const { cluster, partition } = useJobScope(f.where);
  const navigate = useNavigate();
  const [submitting, setSubmitting] = useState(false);
  const [actionError, setActionError] = useState("");
  const now = useNow(30_000).getTime();
  const kept = !!useMe().data?.features.audit; // ended jobs are kept (and paged) in the audit store

  // the list's first page is the jobs topic's, pushed as it changes; the
  // socket away, the list asks for itself as it always did
  const queryKey = useMemo(() => ["jobs", "mine", states.join(","), f.q, cluster, partition], [states, f.q, cluster, partition]);
  const { fed } = useTopic<JobPage>({
    topic: "jobs",
    params: { mine: true, states, q: f.q || undefined, cluster, partition },
    queryKey,
    into: intoFirstPage,
  });
  const list = useInfiniteQuery({
    queryKey,
    queryFn: ({ pageParam }) => searchJobs({ mine: true, states, q: f.q || undefined, cluster, partition, cursor: pageParam || undefined }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
    refetchInterval: fed ? 60_000 : 5_000,
    placeholderData: keepPreviousData,
  });
  // a job that ends moves into the first page: the later pages already
  // loaded have moved by one, and are fetched again (what is shown stays
  // until they come)
  const endedNow = endedIDs(list.data?.pages[0]);
  const endedWas = useRef(endedNow);
  const { refetch } = list;
  const later = (list.data?.pages.length ?? 0) > 1;
  useEffect(() => {
    if (endedWas.current === endedNow) return;
    endedWas.current = endedNow;
    if (fed && later) void refetch();
  }, [endedNow, fed, later, refetch]);
  // one table, as every list: what is under way in the line's order, then the ended
  const rows = useMemo(() => listRows(list.data?.pages), [list.data]);
  // a row whose state or place changed is tinted for a moment
  const { changed } = useChanged(rows, rowId, (j) => `${j.phase}|${j.position ?? ""}|${j.reason ?? ""}|${j.priority}|${j.held ? 1 : 0}`);
  const open = (j: Job) => {
    if (isDevPod(j)) {
      if (j.devpod && j.mine) navigate(`/devpods/${clusterSeg(j.cluster)}/${j.devpod}`);
      return;
    }
    navigate(`/queue/${clusterSeg(j.cluster)}/${j.id}`);
  };
  const table = useJobTable({ columns: COLUMNS, now, onError: setActionError });
  const counts = list.data?.pages[0]?.counts;
  const filtered = text !== "" || chips.length > 0;

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2">
        <JobFilterBar
          q={text}
          chips={chips}
          counts={counts}
          placeholder="过滤：Running cluster: 名称或 ID"
          onQ={setText}
          onChips={setChips}
        />
        <span className="flex-1" />
        <LiveMark fed={fed} />
        <Button variant="primary" onClick={() => setSubmitting(true)}>
          提交任务…
        </Button>
      </div>
      {!kept && <p className="border-b border-line px-3 py-1.5 text-[11px] text-muted">这个控制台没有保留历史任务：这里只有刚结束、还在集群里的任务。</p>}
      {actionError && (
        <div className="border-b border-line px-3 py-1.5">
          <Notice>{actionError}</Notice>
        </div>
      )}
      {list.isError && list.data && (
        <div className="border-b border-line px-3 py-1.5">
          <Notice tone="warm">刷新失败（{failure(list.error)}），显示的是上次的数据。</Notice>
        </div>
      )}
      {list.isError && !list.data ? (
        <EmptyState tone="error" title="任务列表不可用" hint={failure(list.error)} />
      ) : (
        <DataTable<Job>
          fill
          storageKey="queue-mine-5"
          label="我的任务"
          data={rows}
          columns={table.columns}
          getRowId={rowId}
          sorting={NO_SORT}
          onSortingChange={() => {}}
          onEnd={endOf(list)}
          selectable
          canSelect={table.manageable}
          rowClass={(j) => (changed.has(rowId(j)) ? "row-tint" : "")}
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
              title={list.isLoading ? "加载中…" : filtered ? "没有符合条件的任务" : "还没有任务"}
              hint={list.isLoading || filtered ? undefined : "点「提交任务…」，或在 DevPod 里运行 dp job submit。"}
            />
          }
          onRowClick={open}
        />
      )}
      {submitting && <SubmitDialog onClose={() => setSubmitting(false)} />}
      {table.dialogs}
    </div>
  );
}
