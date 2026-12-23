// What the basic mode — the console's own reservations — brings to the
// console's pages (reservemodes/index): shown while reservations are on.
import type { ReservationModeUI } from "../index";
import { AdminReservationsPage } from "./AdminReservationsPage";
import { ReservationsPage } from "./ReservationsPage";

export const basicUI: ReservationModeUI = {
  pages: [
    { path: "reservations", element: <ReservationsPage /> },
    { path: "admin/reservations", element: <AdminReservationsPage />, admin: true },
  ],
  sidebar: [{ to: "/reservations", label: "节点预约", icon: "▥", end: true }],
  admin: [{ to: "/admin/reservations", label: "预约管理", icon: "◷", end: true }],
  titles: [],
  up: {},
};
