// Reservation modes (the console's reservemode): each way of allocating
// reservable machines besides the console's own brings its pages here,
// by its name — what the sidebar lists, the routes, the titles.
import type { ReactNode } from "react";
import type { Me } from "../../data/api";
import { creditUI } from "./credit/ui";

export type ModeItem = { to: string; label: string; icon: string; end?: boolean };

export type ReservationModeUI = {
  /** routes in the console's shell (paths without the leading /); admin: an admin's only */
  pages: { path: string; element: ReactNode; admin?: boolean }[];
  /** the sidebar's items for users, shown where a cluster they see uses the mode */
  sidebar: ModeItem[];
  /** the sidebar's items for admins, shown while the mode is enabled */
  admin: ModeItem[];
  /** page titles (before the console's own) */
  titles: [RegExp, string][];
  /** a page's parent (up a level) */
  up: Record<string, string>;
};

export const reservationModes: Record<string, ReservationModeUI> = {
  credit: creditUI,
};

const known = (names?: string[]) => (names ?? []).map((n) => reservationModes[n]).filter((m): m is ReservationModeUI => !!m);

/** modesInUse: the modes clusters me sees use. */
export const modesInUse = (me: Pick<Me, "features">) => known(me.features.reservationModes);

/** modesEnabled: the modes the console has enabled. */
export const modesEnabled = (me: Pick<Me, "features">) => known(me.features.reservationModesEnabled);

/** every mode's pages, titles and parents, whatever is enabled (routes are cheap; the sidebar decides what is shown) */
export const allModes = () => Object.values(reservationModes);
