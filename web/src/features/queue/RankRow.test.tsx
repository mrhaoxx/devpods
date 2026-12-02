import { describe, expect, it } from "vitest";
import { act, screen } from "@testing-library/react";
import { RankLive } from "./RankRow";
import { LiveHub } from "../../data/live/LiveHub";
import type { SseHandlers } from "../../data/sse";
import { renderWithProviders } from "../../test/render";

// as the stream says them (GPULive): memory in MiB
const gpu = (util: number, memUsed: number) => ({ index: 0, uuid: "u", name: "A100", util, memUsed, memTotal: 80 * 1024 });

describe("RankLive", () => {
  it("draws a rank's GPU use and memory from its DevPod's telemetry, and says the latest", () => {
    let h: SseHandlers | undefined;
    const hub = new LiveHub({
      open: (_u, handlers) => {
        h = handlers;
        return () => {};
      },
    });
    renderWithProviders(<RankLive cluster="st" devpod="u-abc12-0" />, { hub });
    expect(screen.queryByRole("group", { name: "u-abc12-0 实时" })).toBeNull(); // nothing said of it yet
    act(() => h!.onMessage({ ts: "", items: [{ cluster: "st", name: "u-abc12-0", owner: "u", gpu: [gpu(80, 40 * 1024), gpu(90, 60 * 1024)] }] }));
    const g = screen.getByRole("group", { name: "u-abc12-0 实时" });
    expect(g.textContent).toContain("GPU 85%"); // its cards' mean
    expect(g.textContent).toContain("显存 100.0G/160.0G"); // as the DevPod list says it
    expect(g.querySelectorAll("svg")).toHaveLength(2);
    act(() => h!.onMessage({ ts: "", items: [{ cluster: "st", name: "u-abc12-0", owner: "u", gpu: [gpu(10, 40 * 1024), gpu(30, 60 * 1024)] }] }));
    expect(screen.getByRole("group", { name: "u-abc12-0 实时" }).textContent).toContain("GPU 20%");
  });

  it("is absent where telemetry is off, the DevPod is not one the viewer is told of, or it has no cards", () => {
    let h: SseHandlers | undefined;
    const hub = new LiveHub({
      open: (_u, handlers) => {
        h = handlers;
        return () => {};
      },
    });
    const off = renderWithProviders(<RankLive cluster="st" devpod="u-abc12-0" />);
    expect(off.container.textContent).toBe("");
    off.unmount();
    const on = renderWithProviders(<RankLive cluster="st" devpod="u-abc12-0" />, { hub });
    act(() => h!.onMessage({ ts: "", items: [{ cluster: "st", name: "someone-else", owner: "x", gpu: [gpu(50, 1)] }] }));
    expect(on.container.textContent).toBe("");
    act(() => h!.onMessage({ ts: "", items: [{ cluster: "st", name: "u-abc12-0", owner: "u", gpu: [] }] }));
    expect(on.container.textContent).toBe("");
  });
});
