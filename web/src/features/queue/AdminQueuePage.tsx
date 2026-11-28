// 全部任务 (design 2026-11-29): everyone's jobs and the DevPods waiting in
// line, for admins — by state, user, cluster or partition and name, the
// ended a page at a time. Laid out as 全部 DevPod and 预约管理 are.
import { useMemo, useState } from "react";
import { keepPreviousData, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useNavigate, useSearchParams } from "react-router-dom";
import { listPartitions, searchJobs, type Job, type JobPhase, type JobState } from "../../data/api";
import { clusterSeg } from "../../data/cluster";
import { useClusterFilter } from "../../data/clusterFilter";
import { Button } from "../../design/Button";
import { Chip } from "../../design/Chip";
import { DataTable } from "../../design/DataTable";
import { Drawer } from "../../design/Drawer";
import { EmptyState } from "../../design/EmptyState";
import { Input, Notice } from "../../design/Form";
import { RefreshControl } from "../../design/RefreshControl";
import { useAutoRefresh } from "../../lib/autoRefresh";
import { useNow } from "../../lib/useNow";
import { endOf } from "../audit/common";
import { failure, inLine, isDevPod, rowId, useJobTable } from "./jobTable";
import { jobEnded } from "./jobs";
import { PriorityRulesPanel } from "./PriorityRulesPanel";

// the state chips: what each asks for (held waits with 排队, starting runs with 运行中)
const CHIPS: [id: string, label: string, phases: JobPhase[]][] = [
  ["queued", "排队", ["Queued"]],
  ["running", "运行中", ["Starting", "Running"]],
  ["succeeded", "成功", ["Succeeded"]],
  ["failed", "失败", ["Failed"]],
  ["cancelled", "取消", ["Cancelled"]],
  ["timedout", "超时", ["TimedOut"]],
];
const DEFAULT = ["queued", "running"];
const NO_SORT: [] = [];

export function AdminQueuePage() {
  const [params, setParams] = useSearchParams();
  const on = params.has("state") ? params.getAll("state").filter((s) => CHIPS.some(([id]) => id === s)) : DEFAULT;
  const user = params.get("user") ?? "";
  const where = params.get("where") ?? "";
  const q = params.get("q") ?? "";
  const set = (keys: Record<string, string | string[]>) =>
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        for (const [k, v] of Object.entries(keys)) {
          next.delete(k);
          for (const x of Array.isArray(v) ? v : v ? [v] : []) next.append(k, x);
        }
        return next;
      },
      { replace: true },
    );
  const navigate = useNavigate();
  const [every, setEvery] = useAutoRefresh("admin.queue", 5_000);
  const [actionError, setActionError] = useState("");
  const [rules, setRules] = useState(false);
  const now = useNow(30_000).getTime();
  // 集群 / 分区: a partition's name asks for the partition, any other for the cluster
  const partitions = useQuery({ queryKey: ["partitions"], queryFn: listPartitions, staleTime: 60_000 }).data?.items ?? [];
  const isPartition = partitions.some((p) => p.name === where);
  const topCluster = useClusterFilter().filter; // the top bar's choice, when the page names none
  const states: JobState[] = CHIPS.filter(([id]) => on.includes(id)).flatMap(([, , phases]) => phases);
  const list = useInfiniteQuery({
    queryKey: ["jobs", "all", on.join(","), user, where, isPartition, q, topCluster],
    queryFn: ({ pageParam }) =>
      searchJobs({ states, owner: user || undefined, cluster: !isPartition && where ? where : topCluster || undefined, partition: isPartition ? where : undefined, q: q || undefined, cursor: pageParam || undefined }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
    refetchInterval: every || false,
    placeholderData: keepPreviousData,
    enabled: states.length > 0,
  });
  const counts = list.data?.pages[0]?.counts;
  const rows = useMemo(
    (): Job[] => {
      if (states.length === 0) return [];
      // the first page: those under way (DevPods in line among them, by place), then the ended
      const first = list.data?.pages[0];
      const active = (first?.items ?? []).filter((j) => !jobEnded(j));
      const ended = (first?.items ?? []).filter((j) => jobEnded(j));
      return [...inLine(active, first?.devpods), ...ended, ...(list.data?.pages.slice(1).flatMap((p) => p.items) ?? [])];
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [list.data, states.length],
  );
  const table = useJobTable({ columns: ["position", "job", "owner", "state", "cluster", "size", "priority", "limit", "submitted", "actions"], now, onError: setActionError });

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2">
        {CHIPS.map(([id, label, phases]) => (
          <Chip
            key={id}
            active={on.includes(id)}
            count={counts ? phases.reduce((n, p) => n + (counts[p] ?? 0), 0) : undefined}
            onClick={() => set({ state: on.includes(id) ? (on.length > 1 ? on.filter((x) => x !== id) : ["none"]) : [...on, id] })}
          >
            {label}
          </Chip>
        ))}
        <Input aria-label="按用户过滤" placeholder="用户" value={user} onChange={(e) => set({ user: e.target.value })} className="mono !h-7 !w-28 text-xs" />
        <Input aria-label="按集群或分区过滤" placeholder="集群 / 分区" value={where} onChange={(e) => set({ where: e.target.value })} className="mono !h-7 !w-32 text-xs" />
        <Input aria-label="按名称或 ID 过滤" placeholder="名称或 ID" value={q} onChange={(e) => set({ q: e.target.value })} className="!h-7 !w-36 text-xs" />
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
          empty={<EmptyState title={states.length === 0 ? "选一个状态" : list.isLoading ? "加载中…" : "没有符合条件的任务"} />}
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
