// Reservation modes (the console's reservemode): each way of allocating
// reservable machines brings its pages here, by its name — what the
// sidebar lists, the routes, the titles. basic, the console's own
// reservations, is every console's while reservations are on.
import type { ReactNode } from "react";
import type { Me } from "../../data/api";
import { basicUI } from "./basic/ui";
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

/** the built-in mode's name */
export const builtinMode = "basic";

export const reservationModes: Record<string, ReservationModeUI> = {
  [builtinMode]: basicUI,
  credit: creditUI,
};

const known = (names?: string[]) =>
  (names ?? []).filter((n) => n !== builtinMode).map((n) => reservationModes[n]).filter((m): m is ReservationModeUI => !!m);

/** the built-in mode, while reservations are on */
const builtin = (me: Pick<Me, "features">) => (me.features.reservations ? [basicUI] : []);

/** modesInUse: basic while reservations are on, and the modes clusters me sees use. */
export const modesInUse = (me: Pick<Me, "features">) => [...builtin(me), ...known(me.features.reservationModes)];

/** modesEnabled: basic while reservations are on, and the modes the console has enabled. */
export const modesEnabled = (me: Pick<Me, "features">) => [...builtin(me), ...known(me.features.reservationModesEnabled)];

/** every mode's pages, titles and parents, whatever is enabled (routes are cheap; the sidebar decides what is shown) */
export const allModes = () => Object.values(reservationModes);
