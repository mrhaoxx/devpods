import { afterEach, describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { ReservationsPage } from "./ReservationsPage";
import { renderWithProviders, stubFetch, stubMe } from "../../../test/render";

const now = "2026-11-12T02:10:00Z";
const rules = { granularitySeconds: 600, maxDurationSeconds: 0, maxAdvanceSeconds: 1209600, clearNoticeSeconds: 1800, timezone: "Asia/Shanghai", now };
const node = (name: string, o: object = {}) => ({
  name, ready: true, cpu: { allocatable: 64, allocated: 8 }, mem: { allocatable: 1, allocated: 0 }, gpuModel: "A100", gpuTotal: 8, gpuUsed: 0,
  reservable: true, reservationRequired: true, access: "reservation", pending: 0, mine: null, selectable: false, ...o,
});

describe("ReservationsPage in a console of several modes", () => {
  afterEach(() => vi.unstubAllGlobals());

  // a machine of a cluster in another mode (credit), or paused, is not one of basic's
  it("lists only the machines of clusters in basic", async () => {
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cluster: "a" }), node("g306", { cluster: "b", reservationMode: "credit" }), node("g406", { cluster: "c", reservationMode: "gone" })] },
      "/api/reservations": { items: [], partial: { a: false } },
    });
    renderWithProviders(<ReservationsPage />, { me: stubMe({ features: { ...stubMe().features, reservations: true } }) });
    expect(await screen.findByRole("group", { name: "g206 的预约" })).toBeTruthy();
    expect(screen.queryByRole("group", { name: "g306 的预约" })).toBeNull();
    expect(screen.queryByRole("group", { name: "g406 的预约" })).toBeNull();
  });
});
