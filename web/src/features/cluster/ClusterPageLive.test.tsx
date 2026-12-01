import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { ClusterPage } from "./ClusterPage";
import { fakeSocket, lastWS } from "../../test/fakeWS";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";
import type { Socket } from "../../data/ws/socket";

const machine = (name: string, free: number, holders: object[]) => ({ cluster: "st", name, model: "A100", gpu: free, gpuTotal: 8, cpu: 64, cpuTotal: 128, holders });
const mine = (gpus: number) => ({ what: "job", id: "m1", owner: "u", mine: true, gpus, cpus: 16 });
const bobs = (gpus: number) => ({ what: "job", id: "b1", owner: "bob", gpus, cpus: 16 });
const state = (g1: object, g2: object) => ({ items: [{ cluster: "st", machines: [g1, g2] }] });
const first = state(machine("g1", 4, [mine(4)]), machine("g2", 6, [bobs(2)]));
const me = () => stubMe({ user: "u", features: { ...stubMe().features, queue: true } });
const page = (socket?: Socket, answer: unknown = first) => {
  const calls = stubFetch({ "/api/cluster": answer, "/api/partitions": { items: [] } });
  renderWithProviders(
    <Routes>
      <Route path="/cluster" element={<ClusterPage />} />
    </Routes>,
    { me: me(), route: "/cluster", socket },
  );
  return calls;
};
const asked = (calls: { url: URL }[]) => calls.filter((c) => c.url.pathname === "/api/cluster").length;

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.setSystemTime(new Date("2026-12-01T00:00:00Z"));
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ClusterPage, live", () => {
  it("has a legend, and no list of what changed", async () => {
    page();
    const legend = await screen.findByRole("group", { name: "图例" });
    for (const word of ["我的", "别人的", "空"]) expect(legend.textContent).toContain(word);
    expect(screen.queryByText("最近变化")).toBeNull();
    expect(screen.queryByRole("group", { name: "概况" })).toBeNull(); // no strip of numbers above the machines
  });

  it("is fed by the cluster topic; the socket there, the page does not ask for itself", async () => {
    const calls = page(fakeSocket());
    await screen.findByRole("button", { name: "g1 · 空 4/8 卡" });
    act(() => lastWS().open());
    expect(lastWS().subs().some((m) => m.topic === "cluster")).toBe(true);
    act(() => lastWS().answer("cluster", state(machine("g1", 2, [mine(6)]), machine("g2", 6, [bobs(2)]))));
    expect(screen.getByRole("button", { name: "g1 · 空 2/8 卡" })).toBeTruthy();
    expect(screen.getByRole("status").textContent).toBe("实时");
    const before = asked(calls);
    await act(() => vi.advanceTimersByTimeAsync(25_000));
    expect(asked(calls)).toBe(before);
  });

  it("a machine whose cards changed hands is outlined for a moment; the others are not, nor any on the first look", async () => {
    page(fakeSocket());
    const g1 = await screen.findByRole("button", { name: "g1 · 空 4/8 卡" });
    expect(g1.className).not.toContain("tile-ring");
    act(() => lastWS().open());
    act(() => lastWS().answer("cluster", state(machine("g1", 2, [mine(6)]), machine("g2", 6, [bobs(2)]))));
    expect(screen.getByRole("button", { name: "g1 · 空 2/8 卡" }).className).toContain("tile-ring");
    expect(screen.getByRole("button", { name: "g2 · 空 6/8 卡" }).className).not.toContain("tile-ring");
    act(() => void vi.advanceTimersByTime(1900));
    expect(screen.getByRole("button", { name: "g1 · 空 2/8 卡" }).className).not.toContain("tile-ring");
  });

  it("a machine read-only to the viewer is marked 只看 and drawn quieter; its cards are not free to them, and 有空的 does not keep it", async () => {
    page(undefined, state(machine("g1", 4, [mine(4)]), { ...machine("g2", 6, [bobs(2)]), readOnly: true }));
    const g2 = await screen.findByRole("button", { name: "g2 · 只看 · 空 6/8 卡" });
    expect(g2.textContent).toContain("只看");
    expect(g2.className).toContain("opacity-60");
    expect(screen.getByRole("button", { name: "g1 · 空 4/8 卡" }).className).not.toContain("opacity-60");
    expect(screen.getByRole("region", { name: "st" }).textContent).toContain("空 4 卡"); // g1's alone
    fireEvent.click(screen.getByRole("button", { name: "有空的" }));
    expect(screen.queryByRole("button", { name: /g2 ·/ })).toBeNull();
    expect(screen.getByRole("button", { name: "g1 · 空 4/8 卡" })).toBeTruthy();
  });

  it("a tile says its name, what is free, a cell for each card that fades as it changes hands, and its cores in use", async () => {
    page();
    const g1 = await screen.findByRole("button", { name: "g1 · 空 4/8 卡" });
    expect(g1.textContent).toContain("g1");
    expect(g1.textContent).toContain("空 4");
    expect(g1.querySelectorAll(".cell-fade")).toHaveLength(8);
    expect(g1.querySelector('[aria-label="核"]')!.getAttribute("data-used")).toBe("50");
  });
});
