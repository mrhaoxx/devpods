import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { AdminQueuePage } from "./AdminQueuePage";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";

const me = () => stubMe({ user: "root", admin: true, features: { ...stubMe().features, queue: true } });
const job = (id: string, owner: string, phase: string, extra: object = {}) => ({
  id, title: "t-" + id, owner, phase, nodes: 1, gpus: 4, cpus: 48, timeLimitSeconds: 3600, priority: 0, mine: false, canManage: true, submitted: "2026-11-27T02:00:00Z", cluster: "st", ...extra,
});
const page = (route = "/admin/queue") =>
  renderWithProviders(
    <Routes>
      <Route path="/admin/queue" element={<AdminQueuePage />} />
      <Route path="/queue/:cluster/:id" element={<div>job page</div>} />
    </Routes>,
    { me: me(), route },
  );
const asked = (c: { url: URL }) => c.url.pathname === "/api/jobs";

describe("AdminQueuePage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("everyone's jobs in every state by default, as the DevPod table: no chip chosen; a state chip narrows to its states, and off again shows them all", async () => {
    const calls = stubFetch({
      "/api/jobs": (u: URL) =>
        u.searchParams.getAll("state").join() === "Failed"
          ? { items: [job("f0001", "bob", "Failed", { finishedAt: "2026-11-27T03:00:00Z" })], counts: { Queued: 1, Running: 1, Starting: 1, Succeeded: 18204, Failed: 913 } }
          : {
              items: [job("run01", "alice", "Running"), job("wai01", "bob", "Queued", { position: 1, reason: "capacity" })],
              devpods: [{ name: "carol-dev", owner: "carol", mine: false, priority: 0, position: 2, reason: "capacity", queuedAt: "2026-11-27T01:00:00Z", gpus: 1, cpus: 4, cluster: "yc" }],
              counts: { Queued: 1, Running: 1, Starting: 1, Succeeded: 18204, Failed: 913 },
            },
    });
    page();
    await screen.findByText(/run01/);
    const first = calls.find(asked)!;
    expect(first.url.searchParams.getAll("state")).toEqual(["Queued", "Starting", "Running", "Succeeded", "Failed", "Cancelled", "TimedOut"]);
    expect(screen.queryByRole("button", { name: /^全部/ })).toBeNull();
    expect(screen.getByRole("button", { name: /^排队/ }).getAttribute("aria-pressed")).toBe("false");
    expect(screen.getByLabelText("过滤")).toBeTruthy();
    expect(first.url.searchParams.get("mine")).toBeNull();
    expect(within(screen.getByRole("button", { name: /^排队/ })).getByText("1")).toBeTruthy();
    expect(within(screen.getByRole("button", { name: /^运行中/ })).getByText("2")).toBeTruthy(); // starting with running
    expect(within(screen.getByRole("button", { name: /^成功/ })).getByText("18204")).toBeTruthy();
    const table = screen.getByRole("table");
    for (const h of ["排位", "任务", "用户", "状态", "规模"]) expect(within(table).getByText(h)).toBeTruthy();
    expect(within(table).getByText(/DevPod carol-dev/)).toBeTruthy(); // a DevPod in line is a row
    fireEvent.click(screen.getByRole("button", { name: /^失败/ }));
    await waitFor(() => expect(calls.filter(asked).some((c) => c.url.searchParams.getAll("state").join() === "Failed")).toBe(true));
    expect(await screen.findByText(/f0001/)).toBeTruthy();
    // off again: all of them
    fireEvent.click(screen.getByRole("button", { name: /^失败/ }));
    expect(await screen.findByText(/run01/)).toBeTruthy();
    expect(screen.queryByText("选一个状态")).toBeNull();
  });

  it("the filter box — owner:, cluster: (a partition's name asks for it), states, name — is the server's, kept in the address", async () => {
    const calls = stubFetch({
      "/api/jobs": { items: [job("run01", "alice", "Running")], counts: {} },
      "/api/partitions": { items: [{ name: "gpu", clusters: ["st", "mulan"] }] },
    });
    page("/admin/queue?q=owner%3Aalice+cluster%3Agpu+sft&state=succeeded");
    await screen.findByText(/run01/);
    await waitFor(() =>
      expect(
        calls.filter(asked).some((c) => {
          const p = c.url.searchParams;
          return p.get("owner") === "alice" && p.get("partition") === "gpu" && p.get("cluster") === null && p.get("q") === "sft" && p.getAll("state").join() === "Succeeded";
        }),
      ).toBe(true),
    );
    fireEvent.change(screen.getByLabelText("过滤"), { target: { value: "cluster:mulan" } });
    await waitFor(() => expect(calls.filter(asked).some((c) => c.url.searchParams.get("cluster") === "mulan" && c.url.searchParams.get("partition") === null)).toBe(true));
  });

  it("rows are managed: several picked at once, a DevPod in line too; 优先级规则… opens the rules; a row opens the job", async () => {
    const calls = stubFetch({
      "/api/jobs": {
        items: [job("wai01", "bob", "Queued", { position: 1, mine: true }), job("wai02", "carol", "Queued", { position: 2 })],
        devpods: [{ name: "carol-dev", owner: "carol", mine: false, priority: 0, position: 3, reason: "capacity", queuedAt: "2026-11-27T01:00:00Z", gpus: 1, cpus: 4, cluster: "st" }],
        counts: { Queued: 3 },
      },
      "PATCH /api/jobs/wai01": job("wai01", "bob", "Queued"),
      "PATCH /api/jobs/wai02": job("wai02", "carol", "Queued"),
      "/api/admin/job-priority-rules": { items: [] },
    });
    page();
    await screen.findByText(/wai01/);
    // one's own job is not marked: the owner is said as anyone's
    expect(screen.getByText("bob")).toBeTruthy();
    expect(screen.queryByText(/（我）/)).toBeNull();
    fireEvent.click(screen.getByLabelText("选择 st/wai01"));
    fireEvent.click(screen.getByLabelText("选择 st/wai02"));
    fireEvent.click(await screen.findByRole("button", { name: "暂停" }));
    await waitFor(() => expect(["wai01", "wai02"].every((id) => calls.some((c) => c.method === "PATCH" && c.url.pathname === `/api/jobs/${id}` && c.body === JSON.stringify({ held: true })))).toBe(true));
    expect(screen.getByLabelText("选择 st/DevPod carol-dev")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "优先级规则…" }));
    expect(await screen.findByRole("dialog")).toBeTruthy();
  });
});
