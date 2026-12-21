import type { NodeChoice, Reservation, ReservationRules, ResourceType } from "../../data/api";
import { keyOf } from "../../data/cluster";
import { dayStart, fmtClock, fmtDay } from "../../lib/reservations";

export const HOUR = 3_600_000;
export const DAY = HOUR * 24;
export type Hour = NonNullable<ReservationRules["creditHours"]>[number] & { time: number };
export type Period = { start: number; end: number };
export const nodeKey = (b: Reservation) => keyOf({ cluster: b.cluster, name: b.node });
export const live = (b: Reservation) => b.phase === "Active" || b.phase === "Upcoming";
export const clock = (at: number | string) => fmtClock(at).slice(0, 5);
export const periodText = ({ start, end }: Period) =>
  `${fmtDay(start)} ${clock(start)} – ${dayStart(start) === dayStart(end) ? "" : fmtDay(end) + " "}${clock(end)}`;
export const price = (h: Hour, type: ResourceType) => h[`${type}Units` as const];
export const windowAt = (h: Hour, now: number) =>
  Date.parse(h.openAt) <= now ? "open" : Date.parse(h.priorityAt) <= now ? "priority" : "closed";
export const permits = (n: NodeChoice) => (n.access !== "view" && n.access !== "denied") || !!n.manageReservations;

// The current hour is available again as soon as its previous holder releases it.
export function holdsFor(rows: Reservation[]) {
  const holds = new Map<string, Record<ResourceType, Reservation[]>>();
  for (const b of rows) {
    const key = nodeKey(b);
    if (!b.resourceType || b.phase === "Cancelled") continue;
    if (!holds.has(key)) holds.set(key, { gpu: [], cpu: [], whole: [] });
    const parts = holds.get(key)!;
    if (b.resourceType !== "cpu") parts.gpu.push(b);
    if (b.resourceType !== "gpu") parts.cpu.push(b);
    parts.whole.push(b);
  }
  return (key: string, start: number, end: number, type: ResourceType) =>
    holds.get(key)?.[type].filter((b) => Date.parse(b.start) < end && Date.parse(b.end) > start) ?? [];
}
