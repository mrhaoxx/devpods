import { afterEach, describe, expect, it, vi } from "vitest";
import { act, screen, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { QueuePage } from "./QueuePage";
import { intoFirstPage } from "./jobTable";
import { fakeSocket, lastWS } from "../../test/fakeWS";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";
import type { Job, JobPhase } from "../../data/api";
import type { Socket } from "../../data/ws/socket";

const me = () => stubMe({ user: "alice", features: { ...stubMe().features, queue: true } });
const job = (id: string, phase: JobPhase, extra: object = {}): Job => ({
  id, title: "t-" + id, owner: "alice", phase, nodes: 1, gpus: 4, cpus: 48, timeLimitSeconds: 3600, priority: 0, mine: true, canManage: true, submitted: "2026-11-27T02:00:00Z", cluster: "st", ...extra,
});
const page = (socket?: Socket) =>
  renderWithProviders(
    <Routes>
      <Route path="/queue" element={<QueuePage />} />
    </Routes>,
    { me: me(), route: "/queue", socket },
  );
const asked = (calls: { url: URL }[]) => calls.filter((c) => c.url.pathname === "/api/jobs").length;

describe("QueuePage", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("is fed by the jobs topic: what is pushed shows, and the list is not asked for every 5 s", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const calls = stubFetch({ "/api/jobs": { items: [job("old01", "Queued", { position: 1, reason: "capacity" })], counts: {} } });
    const socket = fakeSocket();
    page(socket);
    await screen.findByText(/old01/);
    act(() => lastWS().open());
    const sub = lastWS().subs().find((m) => m.topic === "jobs")!;
    expect(sub.params).toMatchObject({ mine: true });
    act(() => lastWS().answer("jobs", { items: [job("new02", "Running", { startedAt: "2026-11-27T02:10:00Z" })], counts: { Running: 1 } }));
    expect(await screen.findByText(/new02/)).toBeTruthy();
    expect(screen.queryByText(/old01/)).toBeNull();
    const before = asked(calls);
    await act(() => vi.advanceTimersByTimeAsync(16_000));
    expect(asked(calls)).toBe(before);
  });

  it("without the socket asks for the list every 5 s, as before", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const calls = stubFetch({ "/api/jobs": { items: [job("old01", "Queued", { position: 1, reason: "capacity" })], counts: {} } });
    page();
    await screen.findByText(/old01/);
    const before = asked(calls);
    await act(() => vi.advanceTimersByTimeAsync(16_000));
    expect(asked(calls)).toBeGreaterThanOrEqual(before + 3);
  });
});

describe("QueuePage, its layout", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("is one table, as every list: what is under way in the line's order, then the ended — each thing in its column", async () => {
    stubFetch({
      "/api/jobs": {
        items: [
          job("run01", "Running", { attemptAt: new Date(Date.now() - 60_000).toISOString() }),
          job("wai02", "Queued", { position: 1, reason: "capacity", expectedStart: new Date(Date.now() + 702_000).toISOString() }),
          job("end03", "Succeeded", { attemptAt: "2026-11-27T02:18:53Z", finishedAt: "2026-11-27T03:00:00Z" }),
        ],
        counts: { Running: 1, Queued: 1, Succeeded: 1 },
      },
    });
    page();
    const table = await screen.findByRole("table", { name: "我的任务" });
    for (const h of ["排位", "任务", "状态", "原因", "用时 / 预计", "在哪", "规模"]) expect(within(table).getByText(h)).toBeTruthy();
    await within(table).findByText(/run01/);
    const rows = within(table)
      .getAllByRole("row")
      .filter((r) => /run01|wai02|end03/.test(r.textContent ?? ""));
    expect(rows.map((r) => /run01|wai02|end03/.exec(r.textContent ?? "")?.[0])).toEqual(["run01", "wai02", "end03"]);
    // a running job: its pulsing dot, its state, a clock that runs and a bar of its limit
    expect(within(rows[0]).getByRole("img", { name: "运行中" }).className).toContain("run-dot");
    expect(within(rows[0]).getByRole("timer").textContent).toMatch(/^1:0\d$/);
    expect(within(rows[0]).getByRole("progressbar")).toBeTruthy();
    // the state is a badge alone; why it waits has a column of its own
    const cells = (r: HTMLElement) => within(r).getAllByRole("cell").map((c) => c.textContent);
    expect(cells(rows[1])).toContain("等待");
    expect(cells(rows[1]).some((t) => /^空闲卡不够/.test(t ?? ""))).toBe(true);
    // a waiting one: its place, and a countdown to its expected start
    expect(rows[1].textContent).toContain("#1");
    expect(within(rows[1]).getByRole("timer").textContent).toMatch(/^11:4\d$/);
    // an ended one: how it ended, and how long it ran
    expect(within(rows[2]).getByRole("img", { name: "已完成" })).toBeTruthy();
    expect(rows[2].textContent).toContain("41:07");
    // no list of another kind beside the table
    expect(screen.queryByRole("list", { name: "运行中" })).toBeNull();
  });

  it("shows the live mark with a socket, and none without", async () => {
    stubFetch({ "/api/jobs": { items: [], counts: {} } });
    const socket = fakeSocket();
    const { unmount } = page(socket);
    expect((await screen.findByRole("status")).textContent).toBe("连接中…");
    act(() => lastWS().open());
    act(() => lastWS().answer("jobs", { items: [], counts: {} }));
    expect(screen.queryByRole("status")).toBeNull(); // kept current: nothing said
    unmount();
    page();
    await screen.findByText("还没有任务");
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.queryByRole("group", { name: "概况" })).toBeNull(); // no strip of numbers above the list
  });
});

describe("intoFirstPage", () => {
  it("takes the first page's place and keeps the later pages", () => {
    const old = { pages: [{ items: [job("a", "Running")], next: "c1" }, { items: [job("z", "Succeeded")] }], pageParams: ["", "c1"] };
    const got = intoFirstPage({ items: [job("b", "Running")], next: "c1" }, old);
    expect(got.pages.map((p) => p.items[0].id)).toEqual(["b", "z"]);
    expect(got.pageParams).toEqual(["", "c1"]);
  });
  it("with nothing there yet, is the list's first page", () => {
    const got = intoFirstPage({ items: [job("b", "Running")] }, undefined);
    expect(got.pages).toHaveLength(1);
    expect(got.pageParams).toEqual([""]);
  });
});
