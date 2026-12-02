import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { JobPage } from "./JobPage";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";
import { forgetAll } from "./logFeed";

// the output's terminal: what is written to it (xterm itself is not for jsdom)
const xt = vi.hoisted(() => {
  const all: { written: string; disposed: boolean }[] = [];
  class Term {
    written = "";
    disposed = false;
    buffer = { active: { viewportY: 0, baseY: 0 } };
    options = {};
    constructor() {
      all.push(this);
    }
    loadAddon() {}
    open() {}
    dispose() {
      this.disposed = true;
    }
    write(s: string, cb?: () => void) {
      this.written += s;
      cb?.();
    }
    reset() {
      this.written = "";
    }
    scrollToBottom() {}
    scrollToLine() {}
    resize() {}
    onScroll() {
      return { dispose() {} };
    }
    onWriteParsed() {
      return { dispose() {} };
    }
  }
  return { all, Term };
});
vi.mock("@xterm/xterm", () => ({ Terminal: xt.Term }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: class { fit() {} proposeDimensions() { return { cols: 100, rows: 30 }; } } }));
vi.mock("@xterm/addon-search", () => ({ SearchAddon: class { onDidChangeResults() { return { dispose() {} }; } findNext() {} findPrevious() {} clearDecorations() {} } }));
// what the terminal shows, its colour codes aside
const shown = () => (xt.all.filter((t) => !t.disposed).at(-1)?.written ?? "").replace(/\x1b\[[0-9;]*m/g, "");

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
  afterEach(() => {
    forgetAll();
    vi.unstubAllGlobals();
  });

  it("shows the job, its ranks and how each ended, and an ended rank's kept output", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12": ended,
      "/api/jobs/abc12/logs": (u: URL) => new Response(`output of rank ${u.searchParams.get("rank")}\n`, { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page();
    // its state a badge, the words after it
    const state = await screen.findByLabelText("状态");
    expect(within(state).getByText("失败")).toBeTruthy();
    expect(state.textContent).toContain("退出码 3");
    expect(screen.getByLabelText("命令").textContent).toContain("torchrun t.py");
    expect(screen.getByRole("group", { name: "时间线" }).textContent).toContain("失败");
    // not today: its day said too
    expect(screen.getByRole("group", { name: "时间线" }).textContent).toContain("11-27 08:00:00 提交");
    const squares = within(screen.getByRole("list", { name: "角色" }));
    // its size whole, each machine's cores too
    expect(squares.getByTitle("2 台 · 每台 8 卡 + 96 核")).toBeTruthy();
    expect(squares.getByRole("img", { name: "1 · g2 · 失败 · 退出码 3" })).toBeTruthy();
    // every replica said, each on its line, whatever the output shows
    const each = () => within(screen.getByRole("list", { name: "各台" })).getAllByRole("listitem").map((li) => li.textContent);
    expect(each()).toEqual(["0g1已完成退出码 0", "1g2失败退出码 3"]);
    // all ranks together at first, each line saying its rank; the output has most of the page
    const out = within(screen.getByRole("region", { name: "输出" }));
    await waitFor(() => expect(shown()).toBe("0│ output of rank 0\n1│ output of rank 1\n"));
    expect(out.getByRole("log", { name: "输出" })).toBeTruthy();
    // one rank: from the choice above the output
    fireEvent.click(out.getByRole("radio", { name: "1" }));
    await waitFor(() => expect(shown()).toBe("output of rank 1\n"));
    expect(calls.some((c) => c.url.pathname === "/api/jobs/abc12/logs" && c.url.searchParams.get("rank") === "1" && c.url.searchParams.has("tail") && !c.url.searchParams.has("follow"))).toBe(true);
    expect(screen.getByRole("link", { name: "下载" }).getAttribute("href")).toBe("/api/jobs/abc12/logs?rank=1");
    // the squares are to look at: they pick nothing, and the lines stay
    expect(squares.queryAllByRole("button")).toHaveLength(0);
    expect(each()).toHaveLength(2);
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
    expect((await screen.findByLabelText("状态")).textContent).toBe("已暂停恢复后回到原来的位置");
    fireEvent.click(screen.getByRole("button", { name: "恢复" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.body === JSON.stringify({ held: false }))).toBe(true));
    // held: out of the line, no waiting picture asked for
    expect(calls.some((c) => c.url.pathname.endsWith("/wait"))).toBe(false);
  });

  it("a job that ends when stopped says so", async () => {
    stubFetch({
      "/api/jobs/abc12": { ...ended, requeue: false },
      "/api/jobs/abc12/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page();
    expect((await screen.findByRole("region", { name: "概要" })).textContent).toContain("被停时直接结束");
  });

  it("a job started more than once: each start's output, the last first", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12": { ...ended, attempts: 2, preemptions: 1 },
      "/api/jobs/abc12/logs": (u: URL) => new Response(`attempt ${u.searchParams.get("attempt") ?? "last"}\n`, { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page();
    await waitFor(() => expect(shown()).toBe("0│ attempt last\n1│ attempt last\n")); // both ranks'
    // started again: what came before its last start is not all waiting
    expect(screen.getByRole("group", { name: "时间线" }).textContent).toContain("此前 1:00:00");
    fireEvent.click(screen.getByRole("radio", { name: "0" }));
    fireEvent.change(screen.getByLabelText("看第几次"), { target: { value: "1" } });
    await waitFor(() => expect(shown()).toBe("attempt 1\n"));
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
    expect((await screen.findByLabelText("状态")).textContent).toContain("退出码 3");
    await act(() => client.refetchQueries({ queryKey: ["job", "abc12"] }));
    expect(await screen.findByText(/刷新失败/)).toBeTruthy();
    expect(screen.getByLabelText("状态").textContent).toContain("退出码 3");
  });

  it("another user's job: no output, no command, no buttons", async () => {
    stubFetch({ "/api/jobs/abc12": { ...ended, owner: "carol", mine: false, canManage: false, command: undefined, workdir: undefined, phase: "Running", detail: undefined } });
    page();
    expect((await screen.findByLabelText("状态")).textContent).toContain("运行中");
    expect(screen.queryByLabelText("看第几台")).toBeNull();
    expect(screen.queryByText("torchrun t.py")).toBeNull();
    expect(screen.queryByRole("button", { name: "取消任务" })).toBeNull();
    expect(screen.getByText("输出只有任务的主人和管理员能看")).toBeTruthy();
    expect(screen.getByRole("region", { name: "概要" }).textContent).toContain("用户carol");
    expect(screen.queryByLabelText("命令")).toBeNull();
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
    const rows = within(await screen.findByRole("list", { name: "角色" }));
    const worker = within(rows.getByRole("listitem", { name: "worker" }));
    expect(worker.getByText("主")).toBeTruthy();
    expect(worker.getByText("2×4 卡")).toBeTruthy();
    expect(worker.getAllByRole("img")).toHaveLength(2);
    // running: no waiting picture asked for
    expect(calls.some((c) => c.url.pathname.endsWith("/wait"))).toBe(false);
    // the output's choice says the roles
    expect(screen.getByRole("radio", { name: "worker/1" })).toBeTruthy();
    // the master role's command
    expect(screen.getByLabelText("命令").textContent).toContain("python train.py");
    // each replica its line: a replica of the master is not stopped; the ps, ended, may be started again
    const lines = within(screen.getByRole("list", { name: "各台" }));
    expect(lines.getAllByRole("listitem")).toHaveLength(3);
    const w1 = within(lines.getByRole("listitem", { name: "worker/1" }));
    expect(w1.getByRole("link", { name: "u-r1-worker-1" })).toBeTruthy();
    expect(w1.queryByRole("button", { name: "停止" })).toBeNull();
    const ps = within(lines.getByRole("listitem", { name: "ps/0" }));
    expect(ps.getByText(/重启 1 次/)).toBeTruthy();
    fireEvent.click(ps.getByRole("button", { name: "重启" }));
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
    const one = within(within(screen.getByRole("list", { name: "各台" })).getByRole("listitem", { name: "1" }));
    expect(one.getByText(/b\/h1/)).toBeTruthy();
    expect(one.getByRole("link", { name: "u-x1-1" }).getAttribute("href")).toBe("/devpods/b/u-x1-1");
  });

  it("a job that never ran: its wait drawn, its roles not started, no output", async () => {
    stubFetch({
      "/api/jobs/abc12": {
        ...ended, phase: "Cancelled", startedAt: undefined, finishedAt: "2026-11-27T00:02:00Z", ranks: undefined, detail: undefined, nodes: 0, tasks: 2,
        roles: [{ name: "big", replicas: 1, master: true, cpus: 10 }, { name: "small", replicas: 1, cpus: 1 }],
      },
    });
    page();
    const life = await screen.findByRole("group", { name: "时间线" });
    expect(life.textContent).toContain("等待 2:00");
    expect(life.textContent).toContain("取消");
    expect(within(screen.getByRole("list", { name: "角色" })).getByLabelText("big/0 · 未开始")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "输出" })).toBeNull();
    expect(screen.queryByText("还没有输出")).toBeNull();
    expect(screen.queryByRole("list", { name: "各台" })).toBeNull();
  });

  it("many replicas: a square each, the machine named only in its label", async () => {
    const ranks = Array.from({ length: 12 }, (_, i) => ({ rank: i, role: "w", roleIndex: i, node: `g${i + 1}`, devpod: `u-m1-w-${i}`, phase: "Running" }));
    stubFetch({
      "/api/jobs/m1": { ...ended, id: "m1", phase: "Running", finishedAt: undefined, detail: undefined, nodes: 0, tasks: 12, roles: [{ name: "w", replicas: 12, master: true, gpus: 8, cpus: 8 }], ranks },
      "/api/jobs/m1/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page("/queue/st/m1");
    const w = within(await screen.findByRole("listitem", { name: "w" }));
    expect(w.getAllByRole("img")).toHaveLength(12);
    expect(w.queryByText("g12")).toBeNull();
    expect(w.getByRole("img", { name: /^w\/11 · g12/ })).toBeTruthy();
  });

  it("全文 › shows each role's command one flag per line, and copies it whole", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    stubFetch({
      "/api/jobs/r2": {
        ...ended, id: "r2", phase: "Running", finishedAt: undefined, detail: undefined, command: undefined, nodes: 0, tasks: 2,
        roles: [{ name: "ps", replicas: 1, cpus: 2, command: "python ps.py" }, { name: "worker", replicas: 1, master: true, gpus: 4, cpus: 8, command: "python train.py --lr 1e-4 --epochs 3" }],
        ranks: [{ rank: 0, role: "ps", roleIndex: 0, node: "g1", phase: "Running" }, { rank: 1, role: "worker", roleIndex: 0, node: "g2", phase: "Running" }],
      },
      "/api/jobs/r2/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
    });
    page("/queue/st/r2");
    fireEvent.click(await screen.findByRole("button", { name: "全文 ›" }));
    const d = within(await screen.findByRole("dialog"));
    expect(d.getByRole("radio", { name: "命令" }).getAttribute("aria-checked")).toBe("true");
    expect(d.getByLabelText("worker 的命令").textContent).toBe("python train.py \\\n  --lr 1e-4 \\\n  --epochs 3");
    expect(d.getByLabelText("ps 的命令").textContent).toBe("python ps.py");
    fireEvent.click(d.getByRole("button", { name: "复制 worker 的命令" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("python train.py --lr 1e-4 --epochs 3"));
    expect(d.getByText("/home/u/x")).toBeTruthy();
  });

  it("记录 › lists what was done to the job", async () => {
    stubFetch({
      "/api/jobs/abc12": ended,
      "/api/jobs/abc12/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }),
      "/api/jobs/abc12/history": {
        items: [{ ts: "2026-11-27T09:00:00Z", kind: "job", object: "abc12", owner: "alice", actor: "system:queue", via: "system", action: "start", detail: "g1,g2" }],
        next: "",
      },
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "记录 ›" }));
    const d = within(await screen.findByRole("dialog"));
    expect(await d.findByText("启动")).toBeTruthy();
    expect(d.getByText("g1,g2")).toBeTruthy();
    fireEvent.click(d.getByRole("radio", { name: "命令" }));
    expect(d.getByText("torchrun t.py")).toBeTruthy();
  });

  it("without an audit history: no 记录", async () => {
    stubFetch({ "/api/jobs/abc12": ended, "/api/jobs/abc12/logs": () => new Response("", { status: 200, headers: { "Content-Type": "text/plain" } }) });
    renderWithProviders(
      <Routes>
        <Route path="/queue/:cluster/:id" element={<JobPage />} />
      </Routes>,
      { me: stubMe({ user: "u", features: { ...stubMe().features, queue: true, audit: false } }), route: "/queue/st/abc12" },
    );
    expect(await screen.findByRole("button", { name: "全文 ›" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "记录 ›" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "全文 ›" }));
    const d = within(await screen.findByRole("dialog"));
    expect(d.queryByRole("radio", { name: "记录" })).toBeNull();
  });

  it("a part of seconds is said exactly, to the second", async () => {
    stubFetch({ "/api/jobs/abc12": { ...ended, phase: "Cancelled", startedAt: undefined, finishedAt: "2026-11-27T00:00:30Z", ranks: undefined, detail: undefined } });
    page();
    expect((await screen.findByRole("group", { name: "时间线" })).textContent).toContain("等待 0:30");
  });

  it("a script is shown as it was written, not as one command continued", async () => {
    stubFetch({ "/api/jobs/abc12": { ...ended, command: "set -e\ncd /w\npython t.py --lr 1e-4\n" }, "/api/jobs/abc12/logs": () => new Response("", { status: 200 }) });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "全文 ›" }));
    const d = within(await screen.findByRole("dialog"));
    expect(d.getByLabelText("命令全文").textContent).toBe("set -e\ncd /w\npython t.py --lr 1e-4");
  });

  it("an ended job's ranks last seen running are said stopped (a record from before ranks were settled at the end)", async () => {
    stubFetch({
      "/api/jobs/abc12": { ...ended, phase: "Cancelled", detail: undefined, ranks: [{ rank: 0, node: "g1", devpod: "u-abc12-0", phase: "Running" }, { rank: 1, node: "g2", devpod: "u-abc12-1", phase: "Succeeded", exitCode: 0 }] },
      "/api/jobs/abc12/logs": () => new Response("", { status: 200 }),
    });
    page();
    const lines = within(await screen.findByRole("list", { name: "各台" }));
    expect(within(lines.getByRole("listitem", { name: "0" })).getByText("已停止")).toBeTruthy();
    expect(within(lines.getByRole("listitem", { name: "1" })).getByText("已完成")).toBeTruthy();
    expect(screen.queryByText("运行中")).toBeNull();
    expect(within(screen.getByRole("list", { name: "角色" })).getByRole("img", { name: "0 · g1 · 已停止" })).toBeTruthy();
  });
});
