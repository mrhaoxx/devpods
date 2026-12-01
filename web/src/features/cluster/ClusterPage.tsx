// 集群状态 (design 2026-11-30): every machine one may use — a small tile
// each, its cards coloured by whose they are — a section per cluster, a
// group per card model; a machine's next 12 hours on hover, pinned by a
// click. Machines one may not use are not sent: for them they do not exist.
import { useCallback, useEffect, useMemo, useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";
import { ApiFailure, clusterState, listPartitions, type ClusterMachine } from "../../data/api";
import { useClusterFilter } from "../../data/clusterFilter";
import { useMe } from "../../data/queries";
import { useTopic } from "../../data/ws/hooks";
import { LiveMark } from "../../design/LiveMark";
import { Badge } from "../../design/Badge";
import { Chip } from "../../design/Chip";
import { EmptyState } from "../../design/EmptyState";
import { Notice } from "../../design/Form";
import { fmtClock } from "../../lib/reservations";
import { useNow } from "../../lib/useNow";
import { hasRoom, holdsMine, partitionFree, sectionsOf, shortNames, type Group } from "./cells";
import { MachineTile } from "./MachineTile";

const failure = (e: unknown) =>
  e instanceof ApiFailure && e.body.code === "QUEUE_OFF" ? "这个控制台没有开排队" : e instanceof Error ? e.message : String(e);
const cores = (n: number) => `${+n.toFixed(1)}`;
const key = (m: ClusterMachine) => `${m.cluster ?? ""}/${m.name}`;

function groupTitle(g: Group): string {
  return g.model ? `${g.model} · ${g.machines.length} 台 · 空 ${g.gpu} 卡` : `没有卡 · ${g.machines.length} 台 · 空 ${cores(g.cpu)} 核`;
}

export function ClusterPage() {
  const admin = !!useMe().data?.admin;
  const now = useNow(30_000).getTime();
  const [params, setParams] = useSearchParams();
  const room = params.get("room") === "1";
  const mine = params.get("mine") === "1";
  const toggle = (k: "room" | "mine") =>
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        if (next.get(k) === "1") next.delete(k);
        else next.set(k, "1");
        return next;
      },
      { replace: true },
    );
  const top = useClusterFilter().filter; // the top bar's cluster
  // the machines are the cluster topic's, pushed as they change; the socket away, asked for every 10 s
  const { fed } = useTopic({ topic: "cluster", params: {}, queryKey: ["cluster-state"] });
  const state = useQuery({ queryKey: ["cluster-state"], queryFn: clusterState, refetchInterval: fed ? false : 10_000, placeholderData: keepPreviousData });
  const partitions = useQuery({ queryKey: ["partitions"], queryFn: listPartitions, staleTime: 60_000 }).data?.items ?? [];
  // the tile whose timeline shows: pinned by a click, else hovered
  const [hover, setHover] = useState<string | null>(null);
  const [pinned, setPinned] = useState<string | null>(null);
  const onHover = useCallback((k: string, on: boolean) => setHover((h) => (on ? k : h === k ? null : h)), []);
  const onPin = useCallback((k: string) => setPinned((p) => (p === k ? null : k)), []);
  // a timeline closing lets go of its own tile, not of the one the pointer or focus has moved to
  const onClose = useCallback((k: string) => {
    setPinned((p) => (p === k ? null : p));
    setHover((h) => (h === k ? null : h));
  }, []);
  const all = useMemo(() => state.data?.items ?? [], [state.data]);
  const items = useMemo(() => all.filter((c) => !top || !c.cluster || c.cluster === top), [all, top]);
  const sections = useMemo(() => {
    const ss = sectionsOf(items, (m) => (!room || hasRoom(m)) && (!mine || holdsMine(m)));
    // narrowed, a cluster with none kept is not drawn — one not read or away still says so
    return room || mine ? ss.filter((s) => s.machines > 0 || s.error || s.away) : ss;
  }, [items, room, mine]);
  // a pinned machine gone on a refresh (narrowed away, no longer one's to use) pins nothing
  const keys = useMemo(() => new Set(sections.flatMap((s) => s.groups.flatMap((g) => g.machines.map(key)))), [sections]);
  useEffect(() => {
    if (pinned && !keys.has(pinned)) setPinned(null);
  }, [keys, pinned]);

  if (state.isError && !state.data) return <EmptyState tone="error" title={failure(state.error)} />;
  const several = items.length > 1 || items.some((c) => !!c.cluster);
  const shown = sections.reduce((n, s) => n + s.machines, 0);
  // a partition's free is over all its clusters' machines, whichever the top bar shows; one with none here is not said
  const inPart = (clusters: string[]) => all.filter((c) => c.cluster && clusters.includes(c.cluster)).flatMap((c) => c.machines);
  const parts = partitionFree(partitions, all).filter((p) => inPart(partitions.find((x) => x.name === p.name)?.clusters ?? []).length > 0);
  const cardsIn = (name: string) => inPart(partitions.find((x) => x.name === name)?.clusters ?? []).some((m) => m.gpuTotal > 0);

  return (
    <div className="relative flex h-full min-h-0 flex-col overflow-auto">
      <header className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2">
        <Chip active={room} onClick={() => toggle("room")}>
          有空的
        </Chip>
        <Chip active={mine} onClick={() => toggle("mine")}>
          我的
        </Chip>
        <span className="flex-1" />
        <span role="group" aria-label="图例" className="flex flex-wrap items-center gap-x-3 text-[11px] text-muted">
          {[
            ["我的", "bg-run"],
            ["别人的", "bg-[var(--owner-2)]"],
            ["占用", "bg-idle"],
            ["空", "bg-sunk"],
          ].map(([word, tone]) => (
            <span key={word} className="inline-flex items-center gap-1">
              <i aria-hidden="true" className={`inline-block size-2.5 rounded-[2px] ${tone}`} />
              {word}
            </span>
          ))}
        </span>
        {parts.map((p) => (
          <Badge key={p.name}>{`分区 ${p.name} · 空 ${cardsIn(p.name) ? `${p.gpu} 卡` : `${cores(p.cpu)} 核`}`}</Badge>
        ))}
        <LiveMark fed={fed} />
      </header>
      {state.isError && (
        <div className="border-b border-line px-3 py-1.5">
          <Notice tone="warm">刷新失败（{failure(state.error)}），显示的是上次的数据。</Notice>
        </div>
      )}
      {state.isLoading ? (
        <EmptyState title="加载中…" />
      ) : items.length === 0 ? (
        <EmptyState title="没有可用的机器" />
      ) : (
        <>
          {sections.map((s) => (
            <section key={s.cluster ?? ""} aria-label={s.cluster ?? "本集群"} className="border-b border-line px-3 py-2.5">
              <div className="mb-1 flex flex-wrap items-baseline gap-x-2.5">
                {several && <span className="text-sm font-semibold">{s.cluster ?? "本集群"}</span>}
                {!s.error && !s.away && (
                  <span className="text-xs text-muted">
                    {[`${s.machines} 台`, s.groups.some((g) => g.model) ? `空 ${s.gpu} 卡` : "", `空 ${cores(s.cpu)} 核`].filter(Boolean).join(" · ")}
                  </span>
                )}
              </div>
              {s.error && (
                <p className="text-xs text-muted" title={s.error}>
                  读不到这个集群
                </p>
              )}
              {s.away && <p className="text-xs text-muted">{`离线（自 ${fmtClock(s.away)}）`}</p>}
              {s.groups.map((g) => {
                const labels = shortNames(g.machines.map((m) => m.name));
                return (
                <div key={g.model} className="mt-2">
                  <div className="mb-1 text-[11px] text-muted">{groupTitle(g)}</div>
                  <div className="flex flex-wrap gap-1.5">
                    {g.machines.map((m, i) => {
                      const k = key(m);
                      return (
                        <MachineTile
                          key={k}
                          id={k}
                          m={m}
                          label={labels[i]}
                          now={now}
                          admin={admin}
                          open={pinned && keys.has(pinned) ? pinned === k : hover === k}
                          pinned={pinned === k}
                          onHover={onHover}
                          onPin={onPin}
                          onClose={onClose}
                        />
                      );
                    })}
                  </div>
                </div>
                );
              })}
            </section>
          ))}
          {shown === 0 && (room || mine) && <EmptyState title="没有符合条件的机器" />}
        </>
      )}
    </div>
  );
}
