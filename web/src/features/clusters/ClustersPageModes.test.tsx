import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";
import { ClustersPage } from "./ClustersPage";

const base = { connected: true, joined: true, createdAt: new Date().toISOString() };
const row = (name: string) => screen.getByText(name).closest("tr") as HTMLElement;

describe("集群 page and reservation modes", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("each cluster's mode, one naming a mode not enabled flagged paused; choosing one PATCHes it", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [{ ...base, name: "east", reservationMode: "credit", reservationModePaused: true }, { ...base, name: "west" }] },
      "PATCH /api/admin/clusters/east": { ...base, name: "east", reservationMode: "legacy" },
    });
    const me = stubMe({ admin: true, features: { ...stubMe().features, clusters: true, reservations: true, reservationModesEnabled: [] } });
    renderWithProviders(<ClustersPage />, { me });
    await screen.findByText("east");
    const east = within(row("east"));
    expect(east.getByText("未启用的方式：credit")).toBeTruthy();
    fireEvent.change(east.getByLabelText("east 的预约方式"), { target: { value: "legacy" } });
    await waitFor(() => {
      const patch = calls.find((c) => c.method === "PATCH" && c.url.pathname === "/api/admin/clusters/east");
      expect(patch && JSON.parse(patch.body ?? "{}")).toEqual({ reservationMode: "legacy" });
    });
    const west = within(row("west")).getByLabelText("west 的预约方式") as HTMLSelectElement;
    expect([...west.options].map((o) => o.value)).toEqual(["", "legacy"]);
  });

  it("an enabled mode is a choice", async () => {
    stubFetch({ "GET /api/admin/clusters": { items: [{ ...base, name: "east", reservationMode: "credit" }] } });
    const me = stubMe({ admin: true, features: { ...stubMe().features, clusters: true, reservations: true, reservationModesEnabled: ["credit"] } });
    renderWithProviders(<ClustersPage />, { me });
    await screen.findByText("east");
    const east = within(row("east")).getByLabelText("east 的预约方式") as HTMLSelectElement;
    expect([...east.options].map((o) => o.value)).toEqual(["", "legacy", "credit"]);
    expect(east.value).toBe("credit");
    expect(screen.queryByText(/未启用的方式/)).toBeNull();
  });

  it("no mode enabled and none named: no such column", async () => {
    stubFetch({ "GET /api/admin/clusters": { items: [{ ...base, name: "east" }] } });
    const me = stubMe({ admin: true, features: { ...stubMe().features, clusters: true, reservations: true } });
    renderWithProviders(<ClustersPage />, { me });
    await screen.findByText("east");
    expect(screen.queryByLabelText("east 的预约方式")).toBeNull();
  });
});
