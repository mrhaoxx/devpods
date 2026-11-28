// The cards free for the queue now: one small card for each cluster that
// has some, and for each partition; the clusters with none folded away.
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { jobsFree, listPartitions, type QueueFree } from "../../data/api";

const totalOf = (f: QueueFree) => (f.models ?? []).reduce((n, m) => n + m.total, 0);

function Card({ name, free, total, cpu }: { name: string; free: number; total: number; cpu?: number }) {
  const pct = total > 0 ? Math.min(100, (free / total) * 100) : 0;
  return (
    <div role="group" aria-label={`${name} 空闲`} className="min-w-[132px] rounded-md border border-line px-2.5 py-1.5">
      <div className="truncate text-[11px] text-muted">{name}</div>
      <div className="mono text-sm leading-5">
        {free}
        <span className="text-xs text-muted">{total > 0 ? ` / ${total} 卡` : " 卡"}</span>
      </div>
      {total > 0 ? (
        <div className="mt-1 h-1 overflow-hidden rounded-sm bg-sunk">
          <div className="h-full bg-run" style={{ width: `${pct}%` }} />
        </div>
      ) : (
        cpu !== undefined && <div className="mono text-[11px] text-faint">{cpu} 核</div>
      )}
    </div>
  );
}

export function FreeCards() {
  const free = useQuery({ queryKey: ["jobs-free"], queryFn: jobsFree, refetchInterval: 15_000 });
  const parts = useQuery({ queryKey: ["partitions"], queryFn: listPartitions, refetchInterval: 60_000 });
  const [all, setAll] = useState(false);
  const items = free.data?.items ?? [];
  if (items.length === 0) return null; // it cannot be said (or no cluster takes jobs)
  const several = items.length > 1 || !!items[0].cluster;
  const some = items.filter((f) => f.gpu > 0);
  const none = items.filter((f) => f.gpu === 0);
  const partitions = (parts.data?.items ?? []).map((p) => {
    const of = items.filter((f) => f.cluster && p.clusters.includes(f.cluster));
    return { name: `分区 ${p.name}（${p.clusters.join("、")}）`, free: of.reduce((n, f) => n + f.gpu, 0), total: of.reduce((n, f) => n + totalOf(f), 0) };
  });
  return (
    <div className="flex flex-wrap items-stretch gap-2 border-b border-line px-3 py-2" aria-label="队列现在可用">
      {(all ? items : some).map((f) => (
        <Card key={f.cluster ?? ""} name={several ? (f.cluster ?? "本集群") : "现在可用"} free={f.gpu} total={totalOf(f)} cpu={f.cpu} />
      ))}
      {partitions.map((p) => (
        <Card key={p.name} name={p.name} free={p.free} total={p.total} />
      ))}
      {none.length > 0 && (
        <button type="button" onClick={() => setAll(!all)} className="rounded-md border border-dashed border-line px-2.5 text-xs text-muted hover:text-ink">
          {all ? "收起没有空卡的集群" : some.length === 0 && partitions.length === 0 ? `${none.length} 个集群都没有空卡 ▾` : `另 ${none.length} 个集群没有空卡 ▾`}
        </button>
      )}
    </div>
  );
}
