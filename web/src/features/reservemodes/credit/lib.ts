// The console's reservation helpers (lib/reservations), with what a credit
// booking adds: its resource type, its holder's display name.
import * as base from "../../../lib/reservations";
import type { Reservation, BookingType, PartialType } from "./api";

export * from "../../../lib/reservations";

export function reservationName(b: Reservation): string {
  return b.displayName?.trim() || b.user;
}

export function reservationAccount(b: Reservation): string {
  const name = reservationName(b);
  return name === b.user ? name : `${name}（${b.user}）`;
}

export const isWhole = (b: Pick<Reservation, "gpu" | "cpu" | "resourceType">) => (b.resourceType ? b.resourceType === "whole" : base.isWhole(b));

export const amountOf = (b: Pick<Reservation, "gpu" | "cpu" | "resourceType">, cap: base.Amount): base.Amount => {
  if (b.resourceType === "gpu") return { gpu: cap.gpu, cpu: 0 };
  if (b.resourceType === "cpu") return { gpu: 0, cpu: cap.cpu };
  return base.amountOf(b, cap);
};

export const isPartial = (type?: BookingType): type is PartialType => type === "partial-cpu" || type === "partial-gpu";
export const resourceLabels: Record<BookingType, string> = { "partial-cpu": "部分 CPU", "partial-gpu": "部分 GPU", gpu: "GPU only", cpu: "CPU only", whole: "整机" };

/** fmtAmount: a credit booking's resource type, or the amounts of the console's own. */
export function fmtAmount(b: Pick<Reservation, "gpu" | "cpu" | "resourceType">): string {
  if (b.resourceType === "partial-cpu") return `部分 CPU · ${b.cpu} 核`;
  if (b.resourceType === "partial-gpu") return `部分 GPU · ${b.gpu} 张`;
  return b.resourceType ? resourceLabels[b.resourceType] : base.fmtAmount(b);
}
