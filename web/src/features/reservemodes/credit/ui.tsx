// What the credit mode adds to the console's pages (reservemodes/index).
import type { ReservationModeUI } from "../index";
import { AdminCreditsPage } from "./AdminCreditsPage";
import { CreditReservationsPage } from "./CreditReservationsPage";

export const creditUI: ReservationModeUI = {
  pages: [
    { path: "reservations/credit", element: <CreditReservationsPage /> },
    { path: "reservations/credit/mine", element: <CreditReservationsPage key="mine" view="mine" /> },
    { path: "admin/reservations/credit", element: <AdminCreditsPage />, admin: true },
  ],
  sidebar: [
    { to: "/reservations/credit", label: "节点预约（Credit）", icon: "◴", end: true },
    { to: "/reservations/credit/mine", label: "我的预约与额度", icon: "▤" },
  ],
  admin: [{ to: "/admin/reservations/credit", label: "Credit 管理", icon: "◈" }],
  titles: [
    [/^\/admin\/reservations\/credit/, "Credit 管理"],
    [/^\/reservations\/credit/, "节点预约（Credit）"],
  ],
  up: { "/reservations/credit/mine": "/reservations/credit", "/admin/reservations/credit": "/admin" },
};
