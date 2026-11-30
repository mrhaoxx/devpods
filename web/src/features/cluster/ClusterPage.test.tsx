import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { ClusterPage } from "./ClusterPage";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";

const at = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString();
const st = {
  cluster: "st",
  machines: [
    {
      cluster: "st", name: "g3", model: "NVIDIA-B300", gpu: 1, gpuTotal: 8, cpu: 96, cpuTotal: 128,
      holders: [
        { what: "job", id: "a7c1q", owner: "bob", gpus: 4, cpus: 32, until: at(2) },
        { what: "devpod", owner: "carol", gpus: 2, cpus: 0 },
        { what: "reservation", owner: "dave", gpus: 0, cpus: 0, from: at(5), until: at(8) },
      ],
    },
    { cluster: "st", name: "g4", model: "NVIDIA-B300", gpu: 8, gpuTotal: 8, cpu: 128, cpuTotal: 128, holders: [{ what: "reservation", owner: "erin", gpus: 0, cpus: 0, from: at(72), until: at(80) }] },
    { cluster: "st", name: "g7", model: "NVIDIA-B300", gpu: 0, gpuTotal: 8, cpu: 64, cpuTotal: 128, holders: [{ what: "job", id: "m3vq1", owner: "u", mine: true, gpus: 8, cpus: 64, until: at(2) }] },
    { cluster: "st", name: "c1", gpu: 0, gpuTotal: 0, cpu: 40, cpuTotal: 64, holders: [] },
  ],
};
const yc = { cluster: "yc", error: "context deadline exceeded", machines: [] };
const zz = { cluster: "zz", machines: [0, 1].map((i) => ({ cluster: "zz", name: `zz-node-0${i + 1}`, model: "A100", gpu: 8, gpuTotal: 8, cpu: 64, cpuTotal: 64, holders: [] })) };
const away = { cluster: "aw", away: new Date(Date.now() - 600_000).toISOString(), machines: [] };
const me = () => stubMe({ user: "u", features: { ...stubMe().features, queue: true } });
const page = (route = "/cluster", cluster: unknown = { items: [st, yc, zz, away] }) => {
  stubFetch({ "/api/cluster": cluster, "/api/partitions": { items: [{ name: "gpu", clusters: ["st", "yc", "zz"] }, { name: "far", clusters: ["nope"] }] } });
  return renderWithProviders(
    <Routes>
      <Route path="/cluster" element={<ClusterPage />} />
    </Routes>,
    { me: me(), route },
  );
};
const tiles = () => screen.queryAllByRole("button", { name: /· 空 / }).map((b) => b.getAttribute("aria-label"));

describe("ClusterPage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("a section per cluster, a group per model, a tile per machine; a cluster not read says so", async () => {
    page();
    const sec = await screen.findByRole("region", { name: "st" });
    expect(sec.textContent).toContain("4 台 · 空 9 卡");
    expect(within(sec).getByText("NVIDIA-B300 · 3 台 · 空 9 卡")).toBeTruthy();
    expect(within(sec).getByText("没有卡 · 1 台 · 空 40 核")).toBeTruthy();
    expect(tiles().slice(0, 4)).toEqual(["g3 · 空 1/8 卡", "g4 · 空 8/8 卡", "g7 · 空 0/8 卡", "c1 · 空 40/64 核"]);
    // what the machines of a group all begin with is not said on each tile
    expect(screen.getByRole("button", { name: "zz-node-01 · 空 8/8 卡" }).textContent).toMatch(/^01/);
    expect(screen.getByRole("button", { name: "g3 · 空 1/8 卡" }).getAttribute("aria-haspopup")).toBe("dialog");
    // a cluster not read, or gone away, says so in words of the page
    expect(within(screen.getByRole("region", { name: "yc" })).getByText("读不到这个集群")).toBeTruthy();
    expect(screen.queryByText(/context deadline/)).toBeNull();
    expect(within(screen.getByRole("region", { name: "aw" })).getByText(/离线/)).toBeTruthy();
    // a partition's free over its clusters' machines; one with none on the page is not said
    expect(screen.getByText("分区 gpu · 空 25 卡")).toBeTruthy();
    expect(screen.queryByText(/分区 far/)).toBeNull();
  });

  it("有空的 and 我的 narrow the machines", async () => {
    page();
    await screen.findByRole("region", { name: "st" });
    fireEvent.click(screen.getByRole("button", { name: "有空的" }));
    await waitFor(() => expect(tiles()).toEqual(["g3 · 空 1/8 卡", "g4 · 空 8/8 卡", "c1 · 空 40/64 核", "zz-node-01 · 空 8/8 卡", "zz-node-02 · 空 8/8 卡"]));
    fireEvent.click(screen.getByRole("button", { name: "有空的" }));
    fireEvent.click(screen.getByRole("button", { name: "我的" }));
    await waitFor(() => expect(tiles()).toEqual(["g7 · 空 0/8 卡"]));
    // a cluster none of whose machines is kept is not drawn (one not read still says so)
    expect(screen.queryByRole("region", { name: "zz" })).toBeNull();
    expect(screen.getByRole("region", { name: "yc" })).toBeTruthy();
  });

  it("the top bar's cluster narrows the machines, not a partition's free", async () => {
    page("/cluster?cluster=st");
    await screen.findByRole("region", { name: "st" });
    expect(screen.queryByRole("region", { name: "zz" })).toBeNull();
    expect(screen.getByText("分区 gpu · 空 25 卡")).toBeTruthy();
  });

  it("a console without the queue says so in words of the page", async () => {
    page("/cluster", new Response(JSON.stringify({ code: "QUEUE_OFF", message: "the queue is not on in this console" }), { status: 404 }));
    expect(await screen.findByText("这个控制台没有开排队")).toBeTruthy();
  });

  it("a pinned machine gone on a refresh lets the others show their timelines", async () => {
    let n = 0;
    const later = { items: [{ ...st, machines: st.machines.filter((m) => m.name !== "g3") }] };
    const { client } = page("/cluster", () => (n++ === 0 ? { items: [st] } : later));
    fireEvent.click(await screen.findByRole("button", { name: "g3 · 空 1/8 卡" }));
    await act(() => client.refetchQueries({ queryKey: ["cluster-state"] }));
    await waitFor(() => expect(screen.queryByRole("button", { name: /^g3/ })).toBeNull());
    fireEvent.mouseEnter(screen.getByRole("button", { name: "g4 · 空 8/8 卡" }));
    expect(await screen.findByRole("dialog", { name: "g4 时间线" })).toBeTruthy();
  });

  it("hovering a tile shows its timeline; a click pins it, Escape lets it go; only one's own job is a link", async () => {
    page();
    const g3 = await screen.findByRole("button", { name: "g3 · 空 1/8 卡" });
    fireEvent.mouseEnter(g3);
    const pop = within(await screen.findByRole("dialog", { name: "g3 时间线" }));
    expect(pop.getByText("a7c1q")).toBeTruthy();
    expect(pop.queryByRole("link", { name: "a7c1q" })).toBeNull(); // bob's: not mine to open
    expect(pop.getByText("bob")).toBeTruthy();
    expect(pop.getByText("carol")).toBeTruthy();
    expect(pop.getByText("dave")).toBeTruthy();
    expect(pop.getByText("占用")).toBeTruthy();
    fireEvent.click(g3);
    fireEvent.mouseLeave(g3);
    expect(screen.getByRole("dialog", { name: "g3 时间线" })).toBeTruthy(); // pinned
    fireEvent.keyDown(screen.getByRole("dialog", { name: "g3 时间线" }), { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "g3 时间线" })).toBeNull());
    fireEvent.mouseEnter(screen.getByRole("button", { name: "g7 · 空 0/8 卡" }));
    expect((await screen.findByRole("link", { name: "m3vq1" })).getAttribute("href")).toBe("/queue/st/m3vq1");
  });

  it("the keyboard moves from tile to tile, each showing its timeline", async () => {
    page();
    const g3 = await screen.findByRole("button", { name: "g3 · 空 1/8 卡" });
    const g4 = screen.getByRole("button", { name: "g4 · 空 8/8 卡" });
    const g7 = screen.getByRole("button", { name: "g7 · 空 0/8 卡" });
    act(() => g3.focus());
    expect(await screen.findByRole("dialog", { name: "g3 时间线" })).toBeTruthy();
    act(() => g4.focus());
    expect(await screen.findByRole("dialog", { name: "g4 时间线" })).toBeTruthy();
    act(() => g7.focus());
    expect(await screen.findByRole("dialog", { name: "g7 时间线" })).toBeTruthy();
  });

  it("a click on the pinned tile lets it go", async () => {
    page();
    const g3 = await screen.findByRole("button", { name: "g3 · 空 1/8 卡" });
    fireEvent.pointerDown(g3);
    fireEvent.click(g3);
    fireEvent.mouseLeave(g3);
    expect(await screen.findByRole("dialog", { name: "g3 时间线" })).toBeTruthy();
    await act(() => new Promise((r) => setTimeout(r, 20))); // the popover listens for presses outside it once open
    fireEvent.pointerDown(g3, { button: 0 });
    fireEvent.click(g3);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "g3 时间线" })).toBeNull());
  });

  it("a reservation beyond the next 12 hours is not drawn on them", async () => {
    page();
    fireEvent.mouseEnter(await screen.findByRole("button", { name: "g4 · 空 8/8 卡" }));
    const pop = within(await screen.findByRole("dialog", { name: "g4 时间线" }));
    expect(pop.queryByText("erin")).toBeNull();
    expect(pop.getByText("空闲")).toBeTruthy();
  });
});
