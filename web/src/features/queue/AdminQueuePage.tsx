// 全部任务 (design 2026-11-29; filters as the DevPod table's, 2026-11-30):
// everyone's jobs and the DevPods waiting in line, for admins — one list,
// narrowed by a filter box (owner:, cluster:, states, name) and the state
// chips, the ended more as the list scrolls. Laid out as 全部 DevPod and
// 预约管理 are.
import { useMemo, useState } from "react";
import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import { searchJobs, type Job } from "../../data/api";
import { clusterSeg } from "../../data/cluster";
import { Button } from "../../design/Button";
import { DataTable } from "../../design/DataTable";
import { Drawer } from "../../design/Drawer";
import { EmptyState } from "../../design/EmptyState";
import { Notice } from "../../design/Form";
import { RefreshControl } from "../../design/RefreshControl";
import { useAutoRefresh } from "../../lib/autoRefresh";
import { useNow } from "../../lib/useNow";
import { endOf } from "../audit/common";
import { failure, isDevPod, listRows, rowId, useJobTable } from "./jobTable";
import { PriorityRulesPanel } from "./PriorityRulesPanel";
import { JobFilterBar } from "./JobFilterBar";
import { useJobFilter, useJobScope } from "./jobFilter";

const NO_SORT: [] = [];

export function AdminQueuePage() {
  // as the DevPod table: a filter box and the state chips (none: every state)
  const { text, chips, filter: f, states, setText, setChips } = useJobFilter();
  const { cluster, partition } = useJobScope(f.where);
  const navigate = useNavigate();
  const [every, setEvery] = useAutoRefresh("admin.queue", 5_000);
  const [actionError, setActionError] = useState("");
  const [rules, setRules] = useState(false);
  const now = useNow(30_000).getTime();
  const list = useInfiniteQuery({
    queryKey: ["jobs", "all", states.join(","), f.owner, cluster, partition, f.q],
    queryFn: ({ pageParam }) => searchJobs({ states, owner: f.owner, cluster, partition, q: f.q || undefined, cursor: pageParam || undefined }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
    refetchInterval: every || false,
    placeholderData: keepPreviousData,
  });
  const counts = list.data?.pages[0]?.counts;
  const rows = useMemo(() => listRows(list.data?.pages), [list.data]);
  const table = useJobTable({ columns: ["position", "job", "owner", "state", "reason", "time", "cluster", "size", "priority", "limit", "submitted", "actions"], now, onError: setActionError });

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2">
        <JobFilterBar
          q={text}
          chips={chips}
          counts={counts}
          placeholder="过滤：owner: cluster: Running 名称或 ID"
          onQ={setText}
          onChips={setChips}
        />
        <span className="flex-1" />
        <Button onClick={() => setRules(true)}>优先级规则…</Button>
        <RefreshControl every={every} onEvery={setEvery} onRefresh={() => void list.refetch()} busy={list.isFetching} />
      </div>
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
          storageKey="admin-queue"
          label="全部任务"
          data={rows}
          columns={table.columns}
          getRowId={rowId}
          sorting={NO_SORT}
          onSortingChange={() => {}}
          onEnd={endOf(list)}
          selectable
          canSelect={table.manageable}
          bulkBar={(picked, clear) =>
            table.bulkActions(picked, clear).map((a) => (
              <Button key={a.label} variant={a.danger ? "danger" : undefined} disabled={a.disabled} onClick={a.onSelect}>
                {a.label}
              </Button>
            ))
          }
          rowMenu={(picked, bulk, clear) => (bulk ? table.bulkActions(picked, clear) : table.rowActions(picked[0]))}
          empty={<EmptyState title={list.isLoading ? "加载中…" : "没有符合条件的任务"} />}
          onRowClick={(j) => {
            if (isDevPod(j)) {
              if (j.devpod) navigate(`/devpods/${clusterSeg(j.cluster)}/${j.devpod}`);
            } else navigate(`/queue/${clusterSeg(j.cluster)}/${j.id}?from=all`);
          }}
        />
      )}
      <Drawer open={rules} onOpenChange={setRules} title="优先级规则">
        <PriorityRulesPanel />
      </Drawer>
      {table.dialogs}
    </div>
  );
}
