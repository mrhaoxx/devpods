// The job pages' filter box, as the DevPod table's (lib/filter.ts): terms
// separated by spaces, "quoted text" one term —
//   owner:x user:x            whose (the server's owner)
//   cluster:x partition:x     where (a partition's name asks for it)
//   state:x, or a bare state word, English or the chips' own (Running, 失败, …)
//   any other word            the name or id
// Case never matters. All of it is the server's to filter by: the ended jobs
// are many, and only a page of them is here.
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useSearchParams } from "react-router-dom";
import { listPartitions, type JobState } from "../../data/api";
import { useClusterFilter } from "../../data/clusterFilter";
import { tokens } from "../../lib/filter";

export type JobFilter = { states: JobState[]; owner?: string; where?: string; q: string };

/** The state chips: what each asks for (held waits with 排队, starting runs with 运行中). */
export const STATE_CHIPS: [id: string, label: string, states: JobState[]][] = [
  ["queued", "排队", ["Queued"]],
  ["running", "运行中", ["Starting", "Running"]],
  ["succeeded", "成功", ["Succeeded"]],
  ["failed", "失败", ["Failed"]],
  ["cancelled", "取消", ["Cancelled"]],
  ["timedout", "超时", ["TimedOut"]],
];
const ALL: JobState[] = STATE_CHIPS.flatMap(([, , s]) => s);

// the state words: each chip's id and label, and a few more
const WORDS: Record<string, JobState[]> = {
  ...Object.fromEntries(STATE_CHIPS.flatMap(([id, label, s]) => [[id, s], [label, s]])),
  waiting: ["Queued"],
  starting: ["Starting"],
  done: ["Succeeded"],
  canceled: ["Cancelled"],
};

const add = (to: JobState[], ss: JobState[]) => ss.forEach((s) => !to.includes(s) && to.push(s));

export function parseJobFilter(s: string): JobFilter {
  const out: JobFilter = { states: [], q: "" };
  const words: string[] = [];
  for (const t of tokens(s)) {
    const kv = /^(owner|user|cluster|partition|state):(.+)$/i.exec(t);
    const key = kv?.[1].toLowerCase();
    const state = WORDS[(key === "state" ? kv![2] : t).toLowerCase()];
    if (kv && (key === "owner" || key === "user")) out.owner = kv[2];
    else if (kv && (key === "cluster" || key === "partition")) out.where = kv[2];
    else if (state) add(out.states, state);
    else words.push(t);
  }
  out.q = words.join(" ");
  return out;
}

/** statesOf: the chips' states and the typed ones, in the chips' order; none at all: every state. */
export function statesOf(chips: string[], typed: JobState[]): JobState[] {
  const want: JobState[] = [];
  for (const [id, , ss] of STATE_CHIPS) if (chips.includes(id)) add(want, ss);
  add(want, typed);
  if (want.length === 0) return [...ALL];
  return ALL.filter((s) => want.includes(s));
}

/** useJobFilter: the job pages' filter as the address keeps it — q= what is
 * typed, state= once per chip — what it asks for, and how to change it. */
export function useJobFilter() {
  const [params, setParams] = useSearchParams();
  const text = params.get("q") ?? "";
  const chips = params.getAll("state").filter((s) => STATE_CHIPS.some(([id]) => id === s));
  const filter = useMemo(() => parseJobFilter(text), [text]);
  const set = (key: "q" | "state", values: string[]) =>
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        next.delete(key);
        for (const v of values) if (v) next.append(key, v);
        return next;
      },
      { replace: true },
    );
  return {
    text,
    chips,
    filter,
    states: statesOf(chips, filter.states),
    setText: (q: string) => set("q", [q]),
    setChips: (ids: string[]) => set("state", ids),
  };
}

/** useJobScope: what a list is asked of — a partition's name the partition,
 * any other name the cluster; none named, the top bar's cluster. */
export function useJobScope(where?: string): { cluster?: string; partition?: string } {
  const partitions = useQuery({ queryKey: ["partitions"], queryFn: listPartitions, staleTime: 60_000 }).data?.items ?? [];
  const top = useClusterFilter().filter || undefined;
  if (where && partitions.some((p) => p.name === where)) return { partition: where };
  return { cluster: where || top };
}
