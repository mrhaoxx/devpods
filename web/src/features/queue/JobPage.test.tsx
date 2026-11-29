import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { JobPage } from "./JobPage";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";

const me = () => stubMe({ user: "u", features: { ...stubMe().features, queue: true } });
const ended = {
  cluster: "st", id: "abc12", title: "sft", owner: "u", phase: "Failed", detail: { exit: "3" }, nodes: 2, gpus: 8, cpus: 96, timeLimitSeconds: 43200, priority: 5,
  mine: true, canManage: true, submitted: "2026-11-27T00:00:00Z", startedAt: "2026-11-27T01:00:00Z", finishedAt: "2026-11-27T02:00:00Z", attempts: 1,
  command: "torchrun t.py", workdir: "/home/u/x",
  ranks: [
    { rank: 0, node: "g1", devpod: "u-abc12-0", phase: "Succeeded", exitCode: 0, log: "jobs/st/abc12/rank-0.log" },
    { rank: 1, node: "g2", devpod: "u-abc12-1", phase: "Failed", exitCode: 3, log: "jobs/st/abc12/rank-1.log" },
  ],
};
const page = (route = "/queue/st/abc12") =>
  renderWithProviders(
    <Routes>
      <Route path="/queue/:cluster/:id" element={<JobPage />} />
      <Route path="/queue" element={<div>queue page</div>} />
    </Routes>,
    { me: me(), route },
  );

describe("JobPage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("shows the job, its ranks and how each ended, and an ended rank's kept output", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12": ended,
      "/api/jobs/abc12/logs": (u: URL) => new Response(`output of rank ${u.searchParams.get("rank")}\n`, { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page();
    expect(await screen.findByText("失败（退出码 3）")).toBeTruthy();
    expect(screen.getByText("torchrun t.py")).toBeTruthy();
    const ranks = within(screen.getByRole("table", { name: "各台" }));
    expect(ranks.getByText("g2")).toBeTruthy();
    expect(ranks.getByText("3")).toBeTruthy();
    // all ranks together at first, each line saying its rank; the output has most of the page
    const out = within(screen.getByRole("region", { name: "输出" }));
    await out.findByText(/output of rank 1/);
    expect(Array.from(out.getByRole("log").querySelectorAll("[data-line]")).map((r) => r.textContent)).toEqual(["0│ output of rank 0", "1│ output of rank 1"]);
    // one rank: from the choice above the output, or by clicking it in 各台
    fireEvent.click(out.getByRole("radio", { name: "1" }));
    await waitFor(() => expect(Array.from(out.getByRole("log").querySelectorAll("[data-line]")).map((r) => r.textContent)).toEqual(["output of rank 1"]));
    expect(calls.some((c) => c.url.pathname === "/api/jobs/abc12/logs" && c.url.searchParams.get("rank") === "1" && c.url.searchParams.has("tail") && !c.url.searchParams.has("follow"))).toBe(true);
    expect(screen.getByRole("link", { name: "下载" }).getAttribute("href")).toBe("/api/jobs/abc12/logs?rank=1");
    fireEvent.click(ranks.getByText("g1"));
    await waitFor(() => expect(out.getByRole("radio", { name: "0" }).getAttribute("aria-checked")).toBe("true"));
  });

  it("a job's owner changes its priority up to the cap, and holds and releases it while it waits", async () => {
    const waiting = { ...ended, phase: "Queued", position: 2, reason: "capacity", priority: 0, ranks: undefined, startedAt: undefined, finishedAt: undefined, detail: undefined };
    const calls = stubFetch({
      "/api/jobs/abc12": waiting,
      "PATCH /api/jobs/abc12": waiting,
      "/api/clusters/st/jobs/limits": { maxPriority: 5, unlimitedPriority: false, defaultTimeLimitSeconds: 3600, maxTimeLimitSeconds: 86400 },
      "/api/jobs/abc12/history": { items: [], next: "" },
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "改优先级…" }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByText("最高可设 5");
    fireEvent.change(dialog.getByLabelText("优先级"), { target: { value: "9" } });
    expect(dialog.getByText("最高只能设到 5")).toBeTruthy();
    expect((dialog.getByRole("button", { name: "设定" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(dialog.getByLabelText("优先级"), { target: { value: "3" } });
    fireEvent.click(dialog.getByRole("button", { name: "设定" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.body === JSON.stringify({ priority: 3 }))).toBe(true));
    fireEvent.click(screen.getByRole("button", { name: "暂停" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.body === JSON.stringify({ held: true }))).toBe(true));
  });

  it("a held job offers 恢复", async () => {
    const held = { ...ended, phase: "Queued", reason: "held", held: true, ranks: undefined, startedAt: undefined, finishedAt: undefined, detail: undefined };
    const calls = stubFetch({ "/api/jobs/abc12": held, "PATCH /api/jobs/abc12": held, "/api/jobs/abc12/history": { items: [], next: "" } });
    page();
    expect(await screen.findByText("⏸ 已暂停 · 恢复后回到原来的位置")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "恢复" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.body === JSON.stringify({ held: false }))).toBe(true));
  });

  it("a job that ends when stopped says so", async () => {
    stubFetch({
      "/api/jobs/abc12": { ...ended, requeue: false },
      "/api/jobs/abc12/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page();
    expect(await screen.findByText("结束，不再排队")).toBeTruthy();
  });

  it("记录 lists what was done to the job", async () => {
    stubFetch({
      "/api/jobs/abc12": ended,
      "/api/jobs/abc12/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
      "/api/jobs/abc12/history": {
        items: [{ ts: "2026-11-27T09:00:00Z", kind: "job", object: "abc12", owner: "alice", actor: "system:queue", via: "system", action: "start", detail: "g1,g2" }],
        next: "",
      },
    });
    page();
    expect(await screen.findByText("启动")).toBeTruthy();
    expect(screen.getByText("g1,g2")).toBeTruthy();
  });

  it("a job started more than once: each start's output, the last first", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12": { ...ended, attempts: 2, preemptions: 1 },
      "/api/jobs/abc12/logs": (u: URL) => new Response(`attempt ${u.searchParams.get("attempt") ?? "last"}\n`, { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page();
    expect((await screen.findAllByText(/attempt last/)).length).toBe(2); // both ranks'
    fireEvent.click(screen.getByRole("radio", { name: "0" }));
    fireEvent.change(screen.getByLabelText("看第几次"), { target: { value: "1" } });
    expect(await screen.findByText(/attempt 1/)).toBeTruthy();
    expect(calls.some((c) => c.url.pathname === "/api/jobs/abc12/logs" && c.url.searchParams.get("attempt") === "1")).toBe(true);
    expect(screen.getByRole("link", { name: "下载" }).getAttribute("href")).toBe("/api/jobs/abc12/logs?rank=0&attempt=1");
  });

  it("a failed refresh keeps the job shown, saying so", async () => {
    let n = 0;
    stubFetch({
      "/api/jobs/abc12": () => (n++ === 0 ? ended : new Response(JSON.stringify({ code: "UNAVAILABLE", message: "down" }), { status: 503 })),
      "/api/jobs/abc12/logs": new Response("x", { status: 200 }),
    });
    const { client } = page();
    expect(await screen.findByText("失败（退出码 3）")).toBeTruthy();
    await act(() => client.refetchQueries({ queryKey: ["job", "abc12"] }));
    expect(await screen.findByText(/刷新失败/)).toBeTruthy();
    expect(screen.getByText("失败（退出码 3）")).toBeTruthy();
  });

  it("another user's job: no output, no command, no buttons", async () => {
    stubFetch({ "/api/jobs/abc12": { ...ended, owner: "carol", mine: false, canManage: false, command: undefined, workdir: undefined, phase: "Running", detail: undefined } });
    page();
    expect(await screen.findByText(/运行中/)).toBeTruthy();
    expect(screen.queryByLabelText("看第几台")).toBeNull();
    expect(screen.queryByText("torchrun t.py")).toBeNull();
    expect(screen.queryByRole("button", { name: "取消任务" })).toBeNull();
  });

  it("取消 asks first, then cancels", async () => {
    const calls = stubFetch({
      "GET /api/jobs/abc12": { ...ended, phase: "Queued", position: 2, reason: "behind", detail: { head: "x" }, ranks: [], startedAt: undefined, finishedAt: undefined },
      "DELETE /api/jobs/abc12": new Response(null, { status: 204 }),
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "取消任务" }));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "取消任务" }));
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url.pathname === "/api/jobs/abc12")).toBe(true));
  });

  it("重新提交 makes the same job again and goes to it", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12": ended,
      "/api/jobs/abc12/logs": new Response("x", { status: 200 }),
      "POST /api/jobs/abc12/resubmit": { ...ended, id: "new77", phase: "Queued" },
      "/api/jobs/new77": { ...ended, id: "new77", phase: "Queued", position: 1, reason: "capacity", detail: { need: "16", free: "8" }, ranks: [] },
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "重新提交" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url.pathname === "/api/jobs/abc12/resubmit")).toBe(true));
    expect(await screen.findByText(/new77/)).toBeTruthy();
  });
  it("opened from 全部任务, it goes back there", async () => {
    stubFetch({ "/api/jobs/abc12": ended, "/api/jobs/abc12/logs": () => new Response("", { status: 200 }) });
    page("/queue/st/abc12?from=all");
    expect((await screen.findByRole("link", { name: "← 全部任务" })).getAttribute("href")).toBe("/admin/queue");
  });

  it("a job of roles: its roles, each replica by role, and a replica of a role that is not the master stopped or started again", async () => {
    const roles = {
      ...ended, id: "r1", phase: "Running", finishedAt: undefined, detail: undefined, command: undefined, nodes: 0, tasks: 3,
      roles: [{ name: "ps", replicas: 1, cpus: 2, command: "python ps.py" }, { name: "worker", replicas: 2, master: true, gpus: 4, cpus: 8, command: "python train.py" }],
      ranks: [
        { rank: 0, role: "ps", roleIndex: 0, node: "g1", devpod: "u-r1-ps-0", phase: "Failed", exitCode: 1, restarts: 1 },
        { rank: 1, role: "worker", roleIndex: 0, node: "g1", devpod: "u-r1-worker-0", phase: "Running" },
        { rank: 2, role: "worker", roleIndex: 1, node: "g2", devpod: "u-r1-worker-1", phase: "Running" },
      ],
    };
    const calls = stubFetch({
      "/api/jobs/r1": roles,
      "/api/jobs/r1/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
      "POST /api/jobs/r1/peers/ps/0/restart": { want: "restart", state: "ended" },
    });
    page("/queue/st/r1");
    const said = within(await screen.findByRole("list", { name: "角色" })).getAllByRole("listitem").map((li) => li.textContent);
    expect(said).toEqual(["ps ×1  2 核python ps.py", "worker ×2  4 卡  8 核  主python train.py"]);
    const ranks = within(screen.getByRole("table", { name: "各台" }));
    expect(ranks.getByText("ps/0")).toBeTruthy();
    expect(ranks.getByText("worker/1")).toBeTruthy();
    expect(ranks.getByText(/重启 1 次/)).toBeTruthy();
    // the output's choice says the roles
    expect(screen.getByRole("radio", { name: "worker/1" })).toBeTruthy();
    // the master's replicas are not stopped; the ps, ended, may be started again
    expect(ranks.queryByRole("button", { name: "停止" })).toBeNull();
    fireEvent.click(ranks.getByRole("button", { name: "重启" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url.pathname === "/api/jobs/r1/peers/ps/0/restart")).toBe(true));
  });

  it("a job of a partition across clusters: its partition, and each rank's cluster, its DevPod and SSH there", async () => {
    stubFetch({
      "/api/jobs/x1": {
        ...ended, id: "x1", cluster: "a", partition: "gpu", allowCrossCluster: true, phase: "Running", finishedAt: undefined, detail: undefined,
        ranks: [
          { rank: 0, cluster: "a", node: "g1", devpod: "u-x1-0", phase: "Running" },
          { rank: 1, cluster: "b", node: "h1", devpod: "u-x1-1", phase: "Running" },
        ],
      },
      "/api/jobs/x1/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page("/queue/a/x1");
    expect(await screen.findByText("分区 gpu（可跨集群）")).toBeTruthy();
    const ranks = within(screen.getByRole("table", { name: "各台" }));
    expect(ranks.getByText("集群")).toBeTruthy();
    expect(ranks.getByText("b")).toBeTruthy();
    expect(ranks.getByRole("link", { name: "u-x1-1" }).getAttribute("href")).toBe("/devpods/b/u-x1-1");
  });
});
