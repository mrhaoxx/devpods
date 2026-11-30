// Hovering a tile redraws that tile, not every tile and not the groups:
// a page of hundreds of machines must stay quick under the pointer.
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";
import * as cells from "./cells";
import { ClusterPage } from "./ClusterPage";

vi.mock("./cells", async (original) => {
  const m = await original<typeof import("./cells")>();
  return { ...m, cellsOf: vi.fn(m.cellsOf), sectionsOf: vi.fn(m.sectionsOf) };
});

const machine = (name: string) => ({ cluster: "st", name, model: "A100", gpu: 8, gpuTotal: 8, cpu: 64, cpuTotal: 64, holders: [] });

describe("ClusterPage drawing", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("a hover redraws the hovered tile only", async () => {
    stubFetch({ "/api/cluster": { items: [{ cluster: "st", machines: Array.from({ length: 20 }, (_, i) => machine(`g${i + 1}`)) }] }, "/api/partitions": { items: [] } });
    renderWithProviders(
      <Routes>
        <Route path="/cluster" element={<ClusterPage />} />
      </Routes>,
      { me: stubMe({ user: "u", features: { ...stubMe().features, queue: true } }), route: "/cluster" },
    );
    const g1 = await screen.findByRole("button", { name: "g1 · 空 8/8 卡" });
    const tilesBefore = vi.mocked(cells.cellsOf).mock.calls.length;
    const groupsBefore = vi.mocked(cells.sectionsOf).mock.calls.length;
    fireEvent.mouseEnter(g1);
    await screen.findByRole("dialog", { name: "g1 时间线" });
    expect(vi.mocked(cells.sectionsOf).mock.calls.length).toBe(groupsBefore);
    expect(vi.mocked(cells.cellsOf).mock.calls.length - tilesBefore).toBeLessThanOrEqual(2);
  });
});
