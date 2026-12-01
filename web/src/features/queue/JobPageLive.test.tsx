import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, screen, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { JobPage } from "./JobPage";
import { fakeSocket, lastWS } from "../../test/fakeWS";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";
import type { Socket } from "../../data/ws/socket";

const me = () => stubMe({ user: "u", features: { ...stubMe().features, queue: true } });
const base = {
  cluster: "st", id: "abc12", title: "sft", owner: "u", nodes: 2, gpus: 4, cpus: 96, timeLimitSeconds: 3600, priority: 5,
  mine: true, canManage: true, submitted: "2026-11-30T23:00:00Z", attempts: 1, command: "torchrun t.py",
};
const running = {
  ...base, phase: "Running", attemptAt: "2026-11-30T23:45:00Z", startedAt: "2026-11-30T23:46:00Z",
  ranks: [
    { rank: 0, node: "g1", devpod: "u-abc12-0", phase: "Running" },
    { rank: 1, node: "g2", devpod: "u-abc12-1", phase: "Running" },
  ],
};
const waiting = { ...base, phase: "Queued", position: 3, reason: "capacity", expectedStart: "2026-12-01T00:11:42Z" };
const done = { ...running, phase: "Succeeded", finishedAt: "2026-12-01T00:27:07Z", ranks: running.ranks.map((r) => ({ ...r, phase: "Succeeded", exitCode: 0 })) };
const page = (socket?: Socket) =>
  renderWithProviders(
    <Routes>
      <Route path="/queue/:cluster/:id" element={<JobPage />} />
    </Routes>,
    { me: me(), route: "/queue/st/abc12", socket },
  );
const logs = { "/api/jobs/abc12/logs": new Response("", { status: 200 }), "/api/jobs/abc12/wait": { placing: true, position: 3, groups: [] } };
const asked = (calls: { url: URL }[], path: string) => calls.filter((c) => c.url.pathname === path).length;

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.setSystemTime(new Date("2026-12-01T00:00:00Z"));
  vi.stubGlobal("EventSource", undefined);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("JobPage, live", () => {
  it("is fed by the job topic: a pushed change shows, and the job is not asked for meanwhile", async () => {
    const calls = stubFetch({ "/api/jobs/abc12": waiting, ...logs });
    page(fakeSocket());
    expect((await screen.findByRole("group", { name: "状态" })).textContent).toContain("等待");
    act(() => lastWS().open());
    expect(lastWS().subs().find((m) => m.topic === "job")!.params).toEqual({ id: "abc12" });
    act(() => lastWS().answer("job", running));
    expect(screen.getByRole("group", { name: "状态" }).textContent).toContain("运行中");
    expect(screen.getByRole("status").textContent).toBe("实时");
    const before = asked(calls, "/api/jobs/abc12");
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(asked(calls, "/api/jobs/abc12")).toBe(before);
  });

  it("without the socket asks every 3 s, as before, and shows no mark", async () => {
    const calls = stubFetch({ "/api/jobs/abc12": running, ...logs });
    page();
    await screen.findByRole("group", { name: "状态" });
    const before = asked(calls, "/api/jobs/abc12");
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(asked(calls, "/api/jobs/abc12")).toBeGreaterThanOrEqual(before + 3);
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("running: its state large with a running clock from its start being made and what is left of its limit", async () => {
    stubFetch({ "/api/jobs/abc12": running, ...logs });
    page();
    const state = await screen.findByRole("group", { name: "状态" });
    const [ran, left] = within(state).getAllByRole("timer");
    expect(ran.textContent).toBe("15:00");
    expect(left.textContent).toBe("45:00");
    expect(state.textContent).toContain("时限 1h");
    expect(within(state).queryByRole("progressbar")).toBeNull(); // one bar: its life, beneath
    expect(state.querySelector(".run-dot")).toBeTruthy();
    act(() => void vi.advanceTimersByTime(3000));
    expect(ran.textContent).toBe("15:03");
    expect(left.textContent).toBe("44:57");
    expect(screen.getByRole("group", { name: "时间线" })).toBeTruthy(); // its life, as before
  });

  it("waiting: its place large and a countdown to its expected start; the wait picture is fed by its topic", async () => {
    const calls = stubFetch({ "/api/jobs/abc12": waiting, ...logs });
    page(fakeSocket());
    const state = await screen.findByRole("group", { name: "状态" });
    expect(within(state).getByLabelText("排位").textContent).toBe("#3");
    expect(within(state).getByRole("timer").textContent).toBe("11:42");
    expect(state.querySelector(".run-dot")).toBeNull();
    act(() => lastWS().open());
    expect(lastWS().subs().some((m) => m.topic === "job.wait" && (m.params as { id: string }).id === "abc12")).toBe(true);
    act(() => lastWS().answer("job.wait", { placing: true, position: 3, groups: [] }));
    const before = asked(calls, "/api/jobs/abc12/wait");
    await act(() => vi.advanceTimersByTimeAsync(25_000));
    expect(asked(calls, "/api/jobs/abc12/wait")).toBe(before);
  });

  it("ended: how it ended and how long it ran; nothing runs or pulses", async () => {
    stubFetch({ "/api/jobs/abc12": done, ...logs });
    page();
    const state = await screen.findByRole("group", { name: "状态" });
    expect(state.textContent).toContain("用时 42:07");
    expect(within(state).queryByRole("timer")).toBeNull();
    expect(within(state).queryByRole("progressbar")).toBeNull();
    expect(document.querySelector(".run-dot, .run-dot-warm")).toBeNull();
  });
});
