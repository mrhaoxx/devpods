import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { QueuePage } from "./QueuePage";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";

const me = () => stubMe({ features: { ...stubMe().features, queue: true } });
const jobs = [
  { id: "run01", title: "sft", owner: "alice", phase: "Running", nodes: 2, gpus: 8, cpus: 96, timeLimitSeconds: 43200, priority: 200, mine: false, canManage: false, submitted: "2026-11-27T00:00:00Z", startedAt: "2026-11-27T01:00:00Z", preemptible: true },
  { id: "mine1", title: "eval", owner: "u", phase: "Queued", nodes: 1, gpus: 4, cpus: 48, timeLimitSeconds: 3600, priority: 0, mine: true, canManage: true, submitted: "2026-11-27T02:00:00Z", position: 1, reason: "behind", detail: { head: "run01" } },
];
const page = () =>
  renderWithProviders(
    <Routes>
      <Route path="/queue" element={<QueuePage />} />
      <Route path="/queue/:cluster/:id" element={<div>job page</div>} />
    </Routes>,
    { me: me(), route: "/queue" },
  );

describe("QueuePage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("my jobs in progress: what each is doing and where; the tabs say how many; no help paragraph", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-11-27T04:00:00Z"));
    const running = { ...jobs[0], owner: "u", mine: true, canManage: true, cluster: "st", ranks: [{ rank: 0, node: "g1" }, { rank: 1, node: "g2" }] };
    const calls = stubFetch({
      "/api/jobs": { items: [running, jobs[1]], counts: { Running: 1, Queued: 1, Succeeded: 1280, Failed: 4 } },
      "/api/jobs/free": { items: [{ gpu: 4, cpu: 188, maxGPU: 4, machines: 1 }] },
    });
    page();
    await screen.findByText(/run01 · sft/);
    const first = calls.find((c) => c.url.pathname === "/api/jobs")!;
    expect(first.url.searchParams.get("mine")).toBe("1");
    expect(first.url.searchParams.getAll("state")).toEqual(["active"]);
    expect(within(screen.getByRole("button", { name: /进行中/ })).getByText("2")).toBeTruthy();
    expect(within(screen.getByRole("button", { name: /已结束/ })).getByText("1284")).toBeTruthy();
    const table = screen.getByRole("table");
    for (const h of ["任务", "状态", "在哪", "规模"]) expect(within(table).getByText(h)).toBeTruthy();
    expect(within(table).queryByText("用户")).toBeNull(); // they are all mine
    expect(within(table).getByText("st · g1、g2")).toBeTruthy();
    expect(within(table).getByText("● 运行中 · 已 3h，最多再 9h")).toBeTruthy();
    expect(within(table).getByText("○ 等待 · 排在 run01 后")).toBeTruthy();
    expect(screen.queryByText(/任务排队等开放预约的机器/)).toBeNull();
    fireEvent.click(await screen.findByText(/run01 · sft/));
    expect(await screen.findByText("job page")).toBeTruthy();
  });

  it("the top bar's cluster choice narrows my lists; with no history kept, 已结束 says so", async () => {
    const calls = stubFetch({ "/api/jobs": { items: [], counts: {} }, "/api/jobs/free": { items: [] } });
    renderWithProviders(
      <Routes>
        <Route path="/queue" element={<QueuePage />} />
      </Routes>,
      { me: stubMe({ features: { ...stubMe().features, queue: true, audit: false } }), route: "/queue?cluster=st&tab=ended" },
    );
    await waitFor(() => expect(calls.filter((c) => c.url.pathname === "/api/jobs").length).toBeGreaterThan(1));
    expect(calls.filter((c) => c.url.pathname === "/api/jobs").every((c) => c.url.searchParams.get("cluster") === "st")).toBe(true);
    expect(await screen.findByText(/这个控制台没有保留历史任务/)).toBeTruthy();
  });

  it("the cards free now: a card for each cluster with some and each partition, the rest folded", async () => {
    const free = (cluster: string, gpu: number, total: number) => ({ cluster, gpu, cpu: 10, maxGPU: gpu, machines: 1, models: total ? [{ model: "A100", gpu, total, machines: 1 }] : [] });
    stubFetch({
      "/api/jobs": { items: [] },
      "/api/jobs/free": { items: [free("mulan", 16, 64), free("st", 0, 32), free("yc", 0, 0)] },
      "/api/partitions": { items: [{ name: "gpu", clusters: ["mulan", "st"] }] },
    });
    page();
    const mulan = within(await screen.findByRole("group", { name: "mulan 空闲" }));
    expect(mulan.getByText("16")).toBeTruthy();
    expect(mulan.getByText("/ 64 卡")).toBeTruthy();
    expect(within(await screen.findByRole("group", { name: "分区 gpu（mulan、st） 空闲" })).getByText("/ 96 卡")).toBeTruthy();
    expect(screen.queryByRole("group", { name: "st 空闲" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /另 2 个集群没有空卡/ }));
    expect(screen.getByRole("group", { name: "st 空闲" })).toBeTruthy();
  });

  it("a failed refresh keeps what was shown, saying so", async () => {
    let n = 0;
    stubFetch({
      "/api/jobs": () => (n++ === 0 ? { items: jobs } : new Response(JSON.stringify({ code: "UNAVAILABLE", message: "down" }), { status: 503 })),
    });
    const { client } = page();
    await screen.findByText(/run01 · sft/);
    await act(() => client.refetchQueries({ queryKey: ["jobs"] }));
    expect(await screen.findByText(/刷新失败/)).toBeTruthy();
    expect(screen.getByText(/run01 · sft/)).toBeTruthy();
  });

  it("my jobs and my DevPods in line are managed from the list: a row's menu, or several picked at once", async () => {
    const mine2 = { ...jobs[1], id: "mine2", position: 2 };
    const calls = stubFetch({
      "/api/jobs": { items: [jobs[1], mine2], devpods: [{ name: "u-dev", owner: "u", mine: true, priority: 0, position: 3, reason: "behind", queuedAt: "2026-11-27T01:00:00Z", gpus: 1, cpus: 4 }] },
      "/api/jobs/free": { items: [] },
      "PATCH /api/jobs/mine1": jobs[1],
      "PATCH /api/jobs/mine2": mine2,
      "PATCH /api/devpods/u-dev": { devpod: {}, rebuild: false },
    });
    page();
    await screen.findByText(/DevPod u-dev/);
    fireEvent.keyDown(screen.getByRole("button", { name: "mine1 操作" }), { key: "Enter" });
    for (const a of ["改优先级…", "暂停", "取消任务…"]) expect(await screen.findByRole("menuitem", { name: a })).toBeTruthy();
    fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    fireEvent.click(screen.getByLabelText("选择 /mine1"));
    fireEvent.click(screen.getByLabelText("选择 /mine2"));
    fireEvent.click(await screen.findByRole("button", { name: "暂停" }));
    await waitFor(() =>
      expect(["mine1", "mine2"].every((id) => calls.some((c) => c.method === "PATCH" && c.url.pathname === `/api/jobs/${id}` && c.body === JSON.stringify({ held: true })))).toBe(true),
    );
    fireEvent.keyDown(screen.getByRole("button", { name: "DevPod u-dev 操作" }), { key: "Enter" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "取消排队" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.url.pathname === "/api/devpods/u-dev" && c.body === JSON.stringify({ running: false }))).toBe(true));
  });

  it("已结束 lists my ended jobs, the last to end first, a page at a time; the search is the server's", async () => {
    const old = (id: string, finishedAt: string) => ({ ...jobs[1], id, phase: "Succeeded", position: undefined, reason: undefined, detail: undefined, finishedAt });
    const ended = (u: URL) => u.searchParams.getAll("state").includes("Succeeded");
    const calls = stubFetch({
      "/api/jobs": (u: URL) =>
        !ended(u) ? { items: [jobs[1]], counts: { Queued: 1, Succeeded: 2 } } : u.searchParams.get("cursor") === "c2" ? { items: [old("old02", "2026-11-26T01:00:00Z")], next: "" } : { items: [old("old01", "2026-11-27T01:00:00Z")], next: "c2" },
      "/api/jobs/free": { items: [] },
    });
    // the table's box has a height (jsdom gives none): its end is in sight
    const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get() {
        return (this as HTMLElement).hasAttribute("data-table-scroller") ? 290 : 0;
      },
    });
    try {
      page();
      await screen.findByText(/mine1/);
      fireEvent.click(screen.getByRole("button", { name: /已结束/ }));
      expect(await screen.findByText(/old01/)).toBeTruthy();
      expect(await screen.findByText(/old02/)).toBeTruthy();
      const pages = calls.filter((c) => c.url.pathname === "/api/jobs" && ended(c.url));
      expect(pages[0].url.searchParams.getAll("state")).toEqual(["Succeeded", "Failed", "TimedOut", "Cancelled"]);
      expect(pages[0].url.searchParams.get("mine")).toBe("1");
      expect(pages.some((c) => c.url.searchParams.get("cursor") === "c2")).toBe(true);
      fireEvent.change(screen.getByLabelText("搜索名称或 ID"), { target: { value: "sft" } });
      await waitFor(() => expect(calls.some((c) => c.url.pathname === "/api/jobs" && ended(c.url) && c.url.searchParams.get("q") === "sft")).toBe(true));
    } finally {
      if (own) Object.defineProperty(HTMLElement.prototype, "clientHeight", own);
      else delete (HTMLElement.prototype as { clientHeight?: number }).clientHeight;
    }
  });

  it("队列 shows the line as everyone sees it, read only: others' rows have no menu and do not open, mine are marked and open", async () => {
    const calls = stubFetch({
      "/api/jobs": (u: URL) =>
        u.searchParams.get("mine") === "1"
          ? { items: [jobs[1]], counts: { Queued: 1 } }
          : { items: [{ ...jobs[0], position: undefined }, { ...jobs[1], position: 1 }], devpods: [{ owner: "carol", mine: false, priority: 0, position: 2, reason: "capacity", queuedAt: "2026-11-27T01:00:00Z", gpus: 1, cpus: 4 }] },
      "/api/jobs/free": { items: [] },
    });
    page();
    await screen.findByText(/mine1/);
    fireEvent.click(screen.getByRole("button", { name: "队列" }));
    await screen.findByText(/run01 · sft/);
    const lineCall = calls.find((c) => c.url.pathname === "/api/jobs" && c.url.searchParams.get("mine") !== "1")!;
    expect(lineCall.url.searchParams.getAll("state")).toEqual(["active"]);
    const table = screen.getByRole("table");
    for (const h of ["排位", "任务", "用户", "状态", "规模"]) expect(within(table).getByText(h)).toBeTruthy();
    expect(within(table).getByText("u（我）")).toBeTruthy();
    expect(within(table).getByText("alice")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /操作$/ })).toBeNull();
    expect(screen.queryByLabelText("选择 /mine1")).toBeNull();
    // in the line's order: the one under way, then by place — a DevPod in line among the jobs
    const texts = screen.getAllByRole("row").map((r) => r.textContent ?? "");
    const at = (t: string) => texts.findIndex((x) => x.includes(t));
    expect(at("run01")).toBeLessThan(at("mine1"));
    expect(at("mine1")).toBeLessThan(at("DevPod"));
        fireEvent.click(screen.getByText(/run01 · sft/)); // another's: stays
    expect(screen.queryByText("job page")).toBeNull();
    fireEvent.click(screen.getByText(/mine1 · eval/));
    expect(await screen.findByText("job page")).toBeTruthy();
  });

  it("a config of roles is submitted as a job of roles: its roles, a command for each if said, no sizes", async () => {
    const calls = stubFetch({
      "/api/jobs": { items: [] },
      "/api/jobs/limits": { maxPriority: 0, unlimitedPriority: false, defaultTimeLimitSeconds: 86400, maxTimeLimitSeconds: 259200 },
      "/api/devpods": { items: [] },
      "/api/configs": { items: [{ name: "u-set", owner: "u", title: "Set", variables: [], roles: [{ name: "ps", replicas: 1, image: "my/ps:1" }, { name: "worker", replicas: 2, master: true, gpus: 4 }] }] },
      "POST /api/jobs": (_u: URL, init?: RequestInit) => (JSON.parse(String(init?.body)).dryRun ? { position: 1, cpus: 8 } : { id: "new01", phase: "Queued" }),
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "提交任务…" }));
    await screen.findByRole("option", { name: /Set/ }); // the configs have come
    fireEvent.change(screen.getByLabelText("来自"), { target: { value: "config:u-set" } });
    const roles = within(await screen.findByRole("group", { name: "角色" }));
    expect(roles.getByText(/worker ×2/)).toBeTruthy();
    expect(screen.queryByLabelText("台数")).toBeNull();
    expect(screen.queryByLabelText("命令")).toBeNull();
    fireEvent.change(roles.getByLabelText("worker 的命令"), { target: { value: "python other.py" } });
    fireEvent.click(screen.getByRole("button", { name: "提交" }));
    await waitFor(() => {
      const sent = calls.filter((c) => c.method === "POST" && c.url.pathname === "/api/jobs").map((c) => JSON.parse(c.body ?? "{}")).find((b) => !b.dryRun);
      expect(sent).toBeTruthy();
      expect(sent.from).toEqual({ config: "u-set" });
      expect(sent.roleCommands).toEqual({ worker: "python other.py" });
      expect(sent.nodes).toBeUndefined();
      expect(sent.gpus).toBeUndefined();
      expect(sent.command).toBeUndefined();
    });
  });

  it("a working directory the machines may not share is warned of, not refused", async () => {
    const calls = stubFetch({
      "/api/jobs": { items: [] },
      "/api/jobs/limits": { maxPriority: 0, unlimitedPriority: false, defaultTimeLimitSeconds: 86400, maxTimeLimitSeconds: 259200 },
      "/api/devpods": { items: [{ metadata: { name: "u-dev" }, spec: { owner: "u", running: true }, status: {} }] },
      "/api/configs": { items: [] },
      "POST /api/jobs": (_u: URL, init?: RequestInit) =>
        JSON.parse(String(init?.body)).dryRun ? { position: 1, cpus: 4, warnings: ["the job runs in /root, which the machines may not share"] } : { id: "new01", phase: "Queued" },
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "提交任务…" }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByRole("option", { name: "DevPod：u-dev" });
    fireEvent.change(dialog.getByLabelText("来自"), { target: { value: "devpod:u-dev" } });
    fireEvent.change(dialog.getByLabelText("命令"), { target: { value: "make" } });
    fireEvent.change(dialog.getByLabelText("工作目录"), { target: { value: "/root" } });
    expect(await dialog.findByText(/提醒：the job runs in \/root/)).toBeTruthy();
    fireEvent.click(dialog.getByRole("button", { name: "提交" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)).toBe(true));
  });

  it("the form submits what it says, shows where it would stand, and holds the priority to the cap", async () => {
    const calls = stubFetch({
      "/api/jobs": { items: [] },
      "/api/jobs/limits": { maxPriority: 0, unlimitedPriority: false, defaultTimeLimitSeconds: 86400, maxTimeLimitSeconds: 259200 },
      "/api/devpods": { items: [{ metadata: { name: "u-dev" }, spec: { owner: "u", running: true }, status: {} }] },
      "/api/configs": { items: [] },
      "POST /api/jobs": (_u: URL, init?: RequestInit) =>
        JSON.parse(String(init?.body)).dryRun ? { position: 3, expectedStart: "2026-11-27T18:10:00Z", reason: "capacity", cpus: 192 } : { id: "new01", phase: "Queued" },
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "提交任务…" }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByRole("option", { name: "DevPod：u-dev" });
    fireEvent.change(dialog.getByLabelText("来自"), { target: { value: "devpod:u-dev" } });
    fireEvent.change(dialog.getByLabelText("命令"), { target: { value: "torchrun t.py" } });
    fireEvent.change(dialog.getByLabelText("台数"), { target: { value: "2" } });
    fireEvent.click(dialog.getByRole("radio", { name: "8 卡" }));
    fireEvent.change(dialog.getByLabelText("时长上限（小时）"), { target: { value: "12" } });
    fireEvent.click(dialog.getByLabelText(/可被抢占/));
    expect(await dialog.findByText(/提交前预估：排第 3 位，预计/)).toBeTruthy();
    fireEvent.change(dialog.getByLabelText("优先级"), { target: { value: "5" } });
    expect(dialog.getByText(/你最高可填 0/)).toBeTruthy();
    expect((dialog.getByRole("button", { name: "提交" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(dialog.getByLabelText("优先级"), { target: { value: "0" } });
    fireEvent.click(dialog.getByRole("button", { name: "提交" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)).toBe(true));
    const sent = JSON.parse(calls.filter((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)[0].body!);
    expect(sent).toMatchObject({ from: { devpod: "u-dev" }, nodes: 2, gpus: 8, timeLimitSeconds: 43200, priority: 0, preemptible: true, command: "torchrun t.py" });
    expect(sent.requeue).toBeUndefined(); // waiting again is the default: not said
  });

  it("unchecking 被停时重新排队 submits a job that ends when stopped", async () => {
    const calls = stubFetch({
      "/api/jobs": { items: [] },
      "/api/jobs/limits": { maxPriority: 0, unlimitedPriority: false, defaultTimeLimitSeconds: 86400, maxTimeLimitSeconds: 259200 },
      "/api/devpods": { items: [{ metadata: { name: "u-dev" }, spec: { owner: "u", running: true }, status: {} }] },
      "/api/configs": { items: [] },
      "POST /api/jobs": (_u: URL, init?: RequestInit) => (JSON.parse(String(init?.body)).dryRun ? { position: 1, reason: "capacity", cpus: 24 } : { id: "new02", phase: "Queued" }),
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "提交任务…" }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByRole("option", { name: "DevPod：u-dev" });
    fireEvent.change(dialog.getByLabelText("来自"), { target: { value: "devpod:u-dev" } });
    fireEvent.change(dialog.getByLabelText("命令"), { target: { value: "true" } });
    const box = dialog.getByLabelText(/被停时重新排队/) as HTMLInputElement;
    expect(box.checked).toBe(true);
    fireEvent.click(box);
    fireEvent.click(dialog.getByRole("button", { name: "提交" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)).toBe(true));
    const sent = JSON.parse(calls.filter((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)[0].body!);
    expect(sent.requeue).toBe(false);
  });
  it("submits ranks on each machine and a GPU model from the free cards' models", async () => {
    const calls = stubFetch({
      "/api/jobs": { items: [] },
      "/api/jobs/free": { items: [{ gpu: 4, cpu: 188, maxGPU: 4, machines: 2, models: [{ model: "NVIDIA-A100-80GB-PCIe", gpu: 0, total: 3, machines: 3 }, { model: "NVIDIA-GeForce-RTX-4090", gpu: 4, total: 4, machines: 1 }] }] },
      "/api/jobs/limits": { maxPriority: 0, unlimitedPriority: false, defaultTimeLimitSeconds: 86400, maxTimeLimitSeconds: 259200 },
      "/api/devpods": { items: [{ metadata: { name: "u-dev" }, spec: { owner: "u", running: true }, status: {} }] },
      "/api/configs": { items: [] },
      "POST /api/jobs": (_u: URL, init?: RequestInit) => (JSON.parse(String(init?.body)).dryRun ? { position: 1, reason: "capacity", cpus: 24 } : { id: "new03", phase: "Queued" }),
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "提交任务…" }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByRole("option", { name: "DevPod：u-dev" });
    fireEvent.change(dialog.getByLabelText("来自"), { target: { value: "devpod:u-dev" } });
    fireEvent.change(dialog.getByLabelText("命令"), { target: { value: "torchrun t.py" } });
    fireEvent.change(dialog.getByLabelText("每台任务数"), { target: { value: "2" } });
    fireEvent.click(dialog.getByRole("radio", { name: "1 卡" }));
    expect(dialog.getByText("每个任务")).toBeTruthy();
    await dialog.findByRole("option", { name: /NVIDIA-GeForce-RTX-4090/ });
    fireEvent.change(dialog.getByLabelText("GPU 型号"), { target: { value: "NVIDIA-GeForce-RTX-4090" } });
    fireEvent.click(dialog.getByRole("button", { name: "提交" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)).toBe(true));
    const sent = JSON.parse(calls.filter((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)[0].body!);
    expect(sent).toMatchObject({ nodes: 1, tasksPerNode: 2, gpus: 1, gpuModel: "NVIDIA-GeForce-RTX-4090" });
  });
  it("a GPU model of one cluster is not sent for a job of another", async () => {
    const free = (cluster: string, model: string) => ({ cluster, gpu: 4, cpu: 100, maxGPU: 4, machines: 1, models: [{ model, gpu: 4, total: 4, machines: 1 }] });
    const limits = { maxPriority: 0, unlimitedPriority: false, defaultTimeLimitSeconds: 86400, maxTimeLimitSeconds: 259200 };
    const post = (_u: URL, init?: RequestInit) => (JSON.parse(String(init?.body)).dryRun ? { position: 1, reason: "capacity", cpus: 24 } : { id: "new04", phase: "Queued" });
    const calls = stubFetch({
      "/api/jobs": { items: [] },
      "/api/clusters": { items: [{ name: "a", capabilities: ["jobs"] }, { name: "b", capabilities: ["jobs"] }] },
      "/api/jobs/free": { items: [free("a", "NVIDIA-A100-80GB-PCIe"), free("b", "NVIDIA-GeForce-RTX-4090")] },
      "/api/clusters/a/jobs/limits": limits,
      "/api/clusters/b/jobs/limits": limits,
      "/api/devpods": {
        items: [
          { metadata: { name: "u-a" }, cluster: "a", spec: { owner: "u", running: true }, status: {} },
          { metadata: { name: "u-b" }, cluster: "b", spec: { owner: "u", running: true }, status: {} },
        ],
      },
      "/api/configs": { items: [] },
      "POST /api/clusters/a/jobs": post,
      "POST /api/clusters/b/jobs": post,
    });
    page();
    fireEvent.click(await screen.findByRole("button", { name: "提交任务…" }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByRole("option", { name: /DevPod：u-a/ });
    fireEvent.change(dialog.getByLabelText("来自"), { target: { value: "devpod:a/u-a" } });
    fireEvent.change(dialog.getByLabelText("命令"), { target: { value: "true" } });
    await dialog.findByRole("option", { name: /NVIDIA-A100-80GB-PCIe/ });
    fireEvent.change(dialog.getByLabelText("GPU 型号"), { target: { value: "NVIDIA-A100-80GB-PCIe" } });
    fireEvent.change(dialog.getByLabelText("来自"), { target: { value: "devpod:b/u-b" } });
    await dialog.findByRole("option", { name: /NVIDIA-GeForce-RTX-4090/ });
    expect((dialog.getByLabelText("GPU 型号") as HTMLSelectElement).value).toBe("");
    fireEvent.click(dialog.getByRole("button", { name: "提交" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url.pathname === "/api/clusters/b/jobs" && !JSON.parse(c.body ?? "{}").dryRun)).toBe(true));
    const sent = JSON.parse(calls.filter((c) => c.method === "POST" && c.url.pathname === "/api/clusters/b/jobs" && !JSON.parse(c.body ?? "{}").dryRun)[0].body!);
    expect(sent.gpuModel).toBeUndefined();
  });
  it("submits to a partition, across clusters with the host network; a waiting partition job shows its partition", async () => {
    const free = (cluster: string, model: string) => ({ cluster, gpu: 4, cpu: 100, maxGPU: 4, machines: 1, models: [{ model, gpu: 4, total: 4, machines: 1 }] });
    const limits = { maxPriority: 0, unlimitedPriority: false, defaultTimeLimitSeconds: 86400, maxTimeLimitSeconds: 259200 };
    const calls = stubFetch({
      "/api/jobs": { items: [{ ...jobs[1], id: "pq1", partition: "gpu" }] },
      "/api/clusters": { items: [{ name: "a", capabilities: ["jobs"] }, { name: "b", capabilities: ["jobs"] }] },
      "/api/partitions": { items: [{ name: "gpu", clusters: ["a", "b"] }] },
      "/api/jobs/free": { items: [free("a", "NVIDIA-A100-80GB-PCIe"), free("b", "NVIDIA-GeForce-RTX-4090")] },
      "/api/clusters/a/jobs/limits": limits,
      "/api/devpods": { items: [{ metadata: { name: "u-a" }, cluster: "a", spec: { owner: "u", running: true }, status: {} }] },
      "/api/configs": { items: [] },
      "POST /api/clusters/a/jobs": (_u: URL, init?: RequestInit) => (JSON.parse(String(init?.body)).dryRun ? { position: 1, reason: "capacity", cpus: 24 } : { id: "new05", phase: "Queued" }),
    });
    page();
    expect(await screen.findByText("分区 gpu")).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "提交任务…" }));
    const dialog = within(await screen.findByRole("dialog"));
    await dialog.findByRole("option", { name: /DevPod：u-a/ });
    fireEvent.change(dialog.getByLabelText("来自"), { target: { value: "devpod:a/u-a" } });
    fireEvent.change(dialog.getByLabelText("命令"), { target: { value: "true" } });
    await dialog.findByRole("option", { name: /分区 gpu/ });
    fireEvent.change(dialog.getByLabelText("运行在"), { target: { value: "gpu" } });
    // the partition's clusters' models
    await dialog.findByRole("option", { name: /NVIDIA-GeForce-RTX-4090/ });
    expect(dialog.getByRole("option", { name: /NVIDIA-A100-80GB-PCIe/ })).toBeTruthy();
    fireEvent.click(dialog.getByLabelText(/允许跨集群/));
    expect((dialog.getByLabelText(/^使用主机网络/) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(dialog.getByRole("button", { name: "提交" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url.pathname === "/api/clusters/a/jobs" && !JSON.parse(c.body ?? "{}").dryRun)).toBe(true));
    const sent = JSON.parse(calls.filter((c) => c.method === "POST" && !JSON.parse(c.body ?? "{}").dryRun)[0].body!);
    expect(sent).toMatchObject({ partition: "gpu", allowCrossCluster: true, privileges: { hostNetwork: true } });
  });
});
