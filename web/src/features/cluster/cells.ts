// 集群状态's tiles (design 2026-11-30): a machine's cards (its cores, when
// it has none) as parts — mine, each other person's, those neither free
// nor anyone's (占用), the free — and the page's sections and groups.
import type { ClusterMachine, ClusterState } from "../../data/api";

export type Part = { kind: "mine" | "owner" | "busy" | "free"; owner?: string; amount: number };

const HUES = 10; // index.css --owner-0…9: none of them green, which is mine

/** ownerColour: a person's colour — the same everywhere on the page, one of ten (two may share one). */
export const ownerColour = (owner: string): string => {
  let h = 2166136261; // FNV-1a
  for (let i = 0; i < owner.length; i++) {
    h ^= owner.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return `var(--owner-${(h >>> 0) % HUES})`;
};

/** partColour: a part's fill — mine green, another's their colour; busy and free are drawn by class. */
export const partColour = (p: Part): string | undefined => (p.kind === "mine" ? "var(--color-run)" : p.kind === "owner" ? ownerColour(p.owner ?? "") : undefined);

/** partsOf: what holds m now, in its cards (cores for a machine without): mine, then each other's by how much
 * (most first, then by name), then busy — what is neither free nor anyone's — then free. Reservations hold
 * nothing (a permit, not a hold); holders over what there is never make more than it has. */
export function partsOf(m: ClusterMachine): Part[] {
  const cards = m.gpuTotal > 0;
  const tenth = (x: number) => (cards ? x : Math.round(x * 10) / 10); // cores to a tenth: no hair of rounding left as 占用
  const total = tenth(cards ? m.gpuTotal : m.cpuTotal);
  const free = Math.max(0, Math.min(tenth(cards ? m.gpu : m.cpu), total));
  const by = new Map<string, Part>();
  for (const h of m.holders) {
    const amount = h.what === "reservation" ? 0 : tenth(cards ? h.gpus : h.cpus);
    if (amount <= 0) continue;
    const key = h.mine ? "" : h.owner;
    const p = by.get(key) ?? (h.mine ? { kind: "mine" as const, amount: 0 } : { kind: "owner" as const, owner: h.owner, amount: 0 });
    p.amount += amount;
    by.set(key, p);
  }
  const held = [...by.values()].sort((a, b) =>
    a.kind === "mine" ? -1 : b.kind === "mine" ? 1 : b.amount - a.amount || (a.owner ?? "").localeCompare(b.owner ?? ""),
  );
  let taken = tenth(total - free);
  const out: Part[] = [];
  for (const p of held) {
    const amount = tenth(Math.min(p.amount, taken));
    if (amount <= 0) break;
    out.push({ ...p, amount });
    taken = tenth(taken - amount);
  }
  if (taken > 0) out.push({ kind: "busy", amount: taken });
  if (free > 0) out.push({ kind: "free", amount: free });
  return out;
}

/** cellsOf: a card machine's cards, one part each in partsOf's order; none for a machine without cards. */
export function cellsOf(m: ClusterMachine): Part[] {
  if (m.gpuTotal <= 0) return [];
  return partsOf(m).flatMap((p) => Array.from({ length: Math.round(p.amount) }, () => ({ ...p, amount: 1 })));
}

/** naturalCompare: names with numbers in their order — g2 before g10. */
const NATURAL = new Intl.Collator(undefined, { numeric: true }); // made once: one per compare is slow
export const naturalCompare = (a: string, b: string) => NATURAL.compare(a, b);

/** shortNames: a group's names without what they all begin with, up to its last separator (st-b300-n01 → n01);
 * a name left empty, or a group of one, keeps it whole. */
export function shortNames(names: string[]): string[] {
  if (names.length < 2) return names;
  let common = names[0];
  for (const n of names) while (!n.startsWith(common)) common = common.slice(0, -1);
  const cut = Math.max(...["-", "_", ".", "/"].map((c) => common.lastIndexOf(c))) + 1;
  return cut > 0 ? names.map((n) => n.slice(cut) || n) : names;
}

/** hasRoom: something of m is free to the viewer — none of a machine they may only see. */
export const hasRoom = (m: ClusterMachine) => !m.readOnly && (m.gpuTotal > 0 ? m.gpu > 0 : m.cpu > 0);
/** freeOf: what of m is free to the viewer (a machine read-only to them: nothing). */
const freeOf = (m: ClusterMachine) => (m.readOnly ? { gpu: 0, cpu: 0 } : { gpu: m.gpu, cpu: m.cpu });
export const holdsMine = (m: ClusterMachine) => m.holders.some((h) => h.mine);

export type Group = { model: string; machines: ClusterMachine[]; gpu: number; cpu: number }; // model "": no cards
export type Section = { cluster?: string; error?: string; away?: string; machines: number; gpu: number; cpu: number; groups: Group[] };

/** sectionsOf: a section per cluster, a group per card model (machines without cards last), machines in natural
 * order — of those keep keeps, the free summed over them. */
export function sectionsOf(items: ClusterState[], keep: (m: ClusterMachine) => boolean = () => true): Section[] {
  return items.map((c) => {
    const ms = c.machines.filter(keep).sort((a, b) => naturalCompare(a.name, b.name));
    const groups = new Map<string, Group>();
    for (const m of ms) {
      const model = m.gpuTotal > 0 ? m.model || "GPU" : "";
      const g = groups.get(model) ?? { model, machines: [], gpu: 0, cpu: 0 };
      g.machines.push(m);
      g.gpu += freeOf(m).gpu;
      g.cpu += freeOf(m).cpu;
      groups.set(model, g);
    }
    const ordered = [...groups.values()].sort((a, b) => (a.model === "" ? 1 : b.model === "" ? -1 : a.model.localeCompare(b.model)));
    return { cluster: c.cluster, error: c.error, away: c.away, machines: ms.length, gpu: ms.reduce((n, m) => n + freeOf(m).gpu, 0), cpu: ms.reduce((n, m) => n + freeOf(m).cpu, 0), groups: ordered };
  });
}

/** partitionFree: each partition's free, over its clusters' machines (those the viewer may use: all that are sent). */
export function partitionFree(partitions: { name: string; clusters: string[] }[], items: ClusterState[]) {
  return partitions.map((p) => {
    const ms = items.filter((c) => c.cluster && p.clusters.includes(c.cluster)).flatMap((c) => c.machines);
    return { name: p.name, gpu: ms.reduce((n, m) => n + freeOf(m).gpu, 0), cpu: ms.reduce((n, m) => n + freeOf(m).cpu, 0) };
  });
}
