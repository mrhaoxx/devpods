// The credit mode's API (reservemode/credit on the console): its own
// routes, and the console's reservation types with what a credit booking
// adds to them.
import * as base from "../../../data/api";
import { req } from "../../../data/api";
import { apiIn } from "../../../data/cluster";

export * from "../../../data/api";

const qs = (q: Record<string, string | undefined>) =>
  new URLSearchParams(Object.entries(q).filter(([, v]) => v) as [string, string][]).toString();

export type ResourceType = "gpu" | "cpu" | "whole";
export type PartialType = "partial-cpu" | "partial-gpu";
export type BookingType = ResourceType | PartialType;
export type ReservationMode = "basic" | "credit";
export type ReservationChannel = "priority" | "open";

export type CreditEntry = { at: string; cluster?: string; node: string; deltaUnits: number; bookingId: string; reason: string };

export type Reservation = base.Reservation & {
  /** Personal history includes the ledger of this node, even after archiving. */
  entries?: CreditEntry[];
  displayName?: string;
  resourceType?: BookingType;
  quantity?: number;
  memoryMiB?: number;
  bookingId?: string;
  paidUnits?: number;
  channel?: ReservationChannel;
};
export type JobHold = base.JobHold & { displayName?: string };
type CreditPrices = { gpuUnits: number; cpuUnits: number; wholeUnits: number };
type ResRef = { cluster?: string; id: string };

/** The console's reservation rules with credit's (GET /api/reservations/credit/rules). */
export type ReservationRules = base.ReservationRules & {
  creditGranularitySeconds?: number;
  creditPolicy?: {
    partialRatio?: number;
    weeklyUnits: number;
    validityDays: number;
    priorityAdvanceSeconds: number;
    openAdvanceSeconds: number;
    workingStart: number;
    workingEnd: number;
    dailyOpen: number;
  };
  creditHours?: (CreditPrices & {
    start: string;
    priorityAt: string;
    openAt: string;
    working?: boolean;
    remaining?: CreditPrices;
  })[];
  creditFullRefundSeconds?: number;
  creditPartialRefundRatio?: number;
  /** The credit clusters the caller reaches. */
  clusters?: string[];
};
/** getReservationRules: credit's rules, in the shape of the console's (whole hours, no limits of its own). */
export const getReservationRules = async (): Promise<ReservationRules> => {
  const r = await req<Partial<ReservationRules> & { timezone: string; now: string }>("GET", "/api/reservations/credit/rules");
  return { granularitySeconds: r.creditGranularitySeconds ?? 3600, maxDurationSeconds: 0, maxAdvanceSeconds: 0, clearNoticeSeconds: 0, ...r };
};

export const listReservations = (from: string, to: string, mode: ReservationMode = "credit") =>
  req<{ items: Reservation[]; jobs?: JobHold[]; partial?: Record<string, boolean> }>(
    "GET", `/api/reservations?${qs({ from, to, mode })}`,
  );

export type CreditAccount = {
  balanceUnits: number;
  weeklyUnits: number;
  usedThisWeekUnits: number;
  totalUsedUnits?: number;
  grants: { issuedAt: string; expiresAt: string; remainingUnits: number }[];
  entries: CreditEntry[];
};
export const getReservationCredits = () => req<CreditAccount>("GET", "/api/reservations/credit/account?entries=live");

export type CreditOrder = {
  targets: { cluster?: string; node: string }[];
  start: string;
  end: string;
  resourceType: BookingType;
  quantity?: number;
  user?: string;
  purpose?: string;
  /** Set when changing one machine of a booking. */
  id?: string;
  /** Preview the refund for cancelling or releasing that machine. */
  release?: boolean;
};
export type CreditQuote = {
  /** Only the holder and admins see the account or its charge. */
  channel?: ReservationChannel;
  balanceUnits?: number;
  costUnits: number;
  prorated?: boolean;
  chargeUnits?: number;
  refundUnits?: number;
  quoteId: string;
};
export const quoteReservation = (p: CreditOrder) => req<CreditQuote>("POST", "/api/reservations/credit/quote", p);
export const bookReservation = (p: CreditOrder & { purpose: string; requestId: string; quoteId: string }) =>
  req<{ items: Reservation[] }>("POST", "/api/reservations/credit/book", p);

export const reservationsNext = (mode: ReservationMode = "credit") =>
  req<{ current?: base.NextReservation; next?: base.NextReservation }>("GET", `/api/reservations/next?${qs({ mode })}`);
/** listMyReservations: one's credit bookings, archived ones too, the latest start first; pass `next` for the page after. */
export const listMyReservations = (cursor?: string, limit = 50, _mode?: ReservationMode, cluster?: string) =>
  req<{ items: Reservation[]; next?: string }>("GET", `/api/reservations/credit/history?${qs({ limit: String(limit), cursor, cluster })}`);

export const patchReservation = (r: ResRef, body: { start?: string; end?: string; purpose?: string; resourceType?: BookingType; quantity?: number; quoteId?: string }) =>
  req<Reservation>("PATCH", apiIn(r.cluster, `/api/reservations/credit/bookings/${r.id}`), body);
/** Cancel only the schedule the user confirmed, including its phase. */
export function releaseReservation(r: Reservation) {
  const params = new URLSearchParams({
    expectedStart: r.start, expectedEnd: r.end, expectedPhase: r.phase, expectedResourceType: r.resourceType ?? "",
  });
  if (r.quantity != null) params.set("expectedQuantity", String(r.quantity));
  return req<void>("DELETE", apiIn(r.cluster, `/api/reservations/credit/bookings/${r.id}?${params}`));
}

export type AdminCredit = {
  user: string;
  displayName?: string;
  balanceUnits: number;
  totalUsedUnits: number;
  grants: (CreditAccount["grants"][number] & { issuedUnits?: number })[] | null;
};

export const listAdminCredits = (search: string, page: number) =>
  req<{ items: AdminCredit[]; total: number; page: number; pageSize: number; weeklyUnits: number }>(
    "GET", `/api/admin/reservations/credit/accounts?${new URLSearchParams({ q: search, page: String(page) })}`,
  );

export type CreditAuditView = "bookings" | "entries";
export type CreditEntryGroup = { entries: CreditEntry[] };

export function listCreditAudit(user: string, view: CreditAuditView, filters: Record<string, string>) {
  const params = new URLSearchParams({ view, limit: "10" });
  for (const [key, value] of Object.entries(filters)) if (value) params.set(key, value);
  return req<{ items: (Reservation | CreditEntryGroup)[]; next?: string }>(
    "GET", `/api/admin/reservations/credit/users/${encodeURIComponent(user)}/history?${params}`,
  );
}
