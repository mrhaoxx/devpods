import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { renderWithProviders, stubFetch, stubMe } from "../../../test/render";
import { CreditReservationsPage } from "./CreditReservationsPage";
import { dayStart } from "./lib";
import { HOUR } from "./creditSlots";
import { credits } from "./Credits";

const now = "2026-11-12T02:10:00Z";
const midnight = dayStart(Date.parse(now));
const creditHours = Array.from({ length: 4 * 24 }, (_, i) => {
  const start = midnight + i * HOUR;
  const hour = i % 24;
  // The fixture starts on Thursday. The weekend uses the off-peak rate.
  const peak = i < 48 && hour >= 10 && hour < 21;
  const open = peak ? start - 2 * HOUR : dayStart(start) + (hour < 10 || (i >= 48 && hour < 21) ? -6 : 18) * HOUR;
  return {
    start: new Date(start).toISOString(), priorityAt: new Date(start - 24 * HOUR).toISOString(), openAt: new Date(open).toISOString(),
    working: peak, gpuUnits: peak ? 384 : 96, cpuUnits: peak ? 128 : 32, wholeUnits: peak ? 512 : 128,
  };
});
const rules = {
  granularitySeconds: 600, maxDurationSeconds: 0, maxAdvanceSeconds: 1209600,
  clearNoticeSeconds: 1800, timezone: "Asia/Shanghai", now, creditGranularitySeconds: 3600, clusters: ["alpha", "beta"],
  creditHours, creditFullRefundSeconds: 7200, creditPartialRefundRatio: 0.75,
  creditPolicy: {
    weeklyUnits: 25 * 512, validityDays: 28, priorityAdvanceSeconds: 24 * 3600, openAdvanceSeconds: 2 * 3600,
    workingStart: 10, workingEnd: 21, dailyOpen: 18,
  },
};
const node = (cluster: string, gpuTotal = 8) => ({
  name: "n1", cluster, gpuTotal, cpu: { allocatable: 192 }, reservable: true, access: "reservation",
});
const credit = { alpha: true, beta: true, gamma: false };
const nodes = { items: [node("alpha"), node("beta"), node("gamma"), node("delta", 0)] };
const account = {
  balanceUnits: 12801, weeklyUnits: 12800, usedThisWeekUnits: 256, totalUsedUnits: 4736,
  grants: [{ issuedAt: "2026-11-02T16:00:00Z", expiresAt: "2026-11-30T16:00:00Z", remainingUnits: 1 }],
  entries: [{ at: now, cluster: "alpha", node: "n1", deltaUnits: -256, bookingId: "book-1", reason: "book" }],
};
const quote = { balanceUnits: 12800, channel: "priority", chargeUnits: 512, costUnits: 512, refundUnits: 0, quoteId: "q1" };
const r = { cluster: "alpha", id: "r1", bookingId: "book-1", node: "n1", user: "alice", start: "2026-11-12T04:00:00Z", end: "2026-11-12T06:00:00Z", phase: "Upcoming", mine: true, canManage: true, resourceType: "gpu", channel: "priority", paidUnits: 768 };
const stubs = {
  "/api/reservations/credit/rules": rules,
  "/api/nodes": nodes,
  "/api/reservations": { items: [], credit },
  "/api/reservations/next": {},
  "/api/reservations/credit/account": account,
  "POST /api/reservations/credit/quote": quote,
  "POST /api/reservations/credit/book": { items: [r] },
};
// credit's history (GET /api/reservations/credit/history) answers as the
// timeline did when PR #3 served it as ?mine=1&mode=credit
const stubCredit = (routes: Record<string, unknown>) => stubFetch({ "/api/reservations/credit/history": routes["/api/reservations"], ...routes });
const renderMine = () => renderWithProviders(<CreditReservationsPage view="mine" />, { route: "/reservations/credit/mine" });
const selectNode = async (name: string) => fireEvent.click(await screen.findByRole("checkbox", { name }));
const selectTime = (name: string) => screen.getByRole("combobox", { name }) as HTMLSelectElement;
const orderDialog = () => within(screen.getByRole("dialog", { name: "确认预约订单" }));
const confirmOrder = () => fireEvent.click(orderDialog().getByRole("button", { name: "确认提交" }));
const ordered = (calls: ReturnType<typeof stubFetch>) => calls.filter((c) => c.url.pathname === "/api/reservations/credit/book");
const quoted = (calls: ReturnType<typeof stubFetch>) => JSON.parse(calls.filter((c) => c.url.pathname === "/api/reservations/credit/quote").at(-1)!.body!);
const fillPurpose = () => fireEvent.change(screen.getByLabelText("用途"), { target: { value: "跑基准" } });
const input = (d: ReturnType<typeof within>, name: string) => d.getByLabelText(name) as HTMLInputElement | HTMLTextAreaElement;
const slot = (cluster: string, hour: number, resource: "GPU" | "CPU" | "整机" = "GPU") =>
  within(screen.getByRole("group", { name: `${cluster}/n1 的预约` })).getByRole("button", {
    name: new RegExp(`^${cluster}/n1 · 11-12 ${hour}:00 · ${resource} ·`),
  });
const resourceRadio = (name: string) =>
  within(screen.getByRole("form", { name: "本次预约" })).getByRole("radio", { name }) as HTMLInputElement;
// Browsers dispatch a click after pointerup. A single mouse click must only toggle once.
function mouseSelect(from: HTMLElement, to = from) {
  if (!("PointerEvent" in window)) vi.stubGlobal("PointerEvent", MouseEvent);
  fireEvent.pointerDown(from, { button: 0 });
  if (from !== to) fireEvent.pointerOver(to);
  fireEvent.pointerUp(to, { button: 0 });
  if (from === to) fireEvent.click(to, { detail: 1 });
}

it("rounds Credit amounts for display after calculating in ledger units", () => {
  expect(credits(341)).toBe("0.666");
  expect(credits(32)).toBe("0.063");
  expect(credits(-32)).toBe("-0.063");
  expect(credits(-1)).toBe("-0.002");
  expect(credits(32 * 2)).toBe("0.125");
});

describe("shared reservation credit", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(now));
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("shows time ranges, billing and refunds together in the booking guide", async () => {
    stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    fireEvent.click(await screen.findByRole("button", { name: "预约指南" }));
    const guide = await screen.findByRole("dialog", { name: "预约指南" });
    const intro = within(guide).getByRole("heading", { name: "怎么选时间和资源？" }).closest("section")!;
    expect(within(intro).getAllByRole("term").map((el) => el.textContent)).toEqual(["白天", "夜间", "周末"]);
    expect(within(intro).getAllByRole("definition").map((el) => el.textContent)).toEqual([
      "周一至周五 10:00 至 21:00", "周一至周四 21:00 至次日 10:00", "周五 21:00 至下周一 10:00",
    ]);
    expect(within(guide).getByRole("columnheader", { name: "白天" })).toBeTruthy();
    for (const term of ["GPU only", "CPU only", "整机", "0.75", "0.25", "3.375 Credit", "优先预约", "开放预约", "余额为零", "已过期"]) {
      expect(guide.textContent).toContain(term);
    }
    for (const term of ["意向", "集中分配", "提前挂单", "工作时段", "可跨集群多选", "填写用途"]) expect(guide.textContent).not.toContain(term);
    fireEvent.click(within(guide).getByRole("button", { name: "关闭" }));
    expect(screen.queryByRole("dialog", { name: "预约指南" })).toBeNull();
    expect(screen.queryByRole("button", { name: "计费与退款规则" })).toBeNull();
  });

  it("describes CLI booking and copies the signed-in user's SSH help command", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    stubFetch(stubs);
    const me = stubMe({ cli: "devpod", ssh: { host: "gw.example.com", port: 2222, loginSuffix: "hpc" } });
    renderWithProviders(<CreditReservationsPage />, { me });
    fireEvent.click(await screen.findByRole("button", { name: "CLI 预约" }));
    const dialog = within(screen.getByRole("dialog", { name: "CLI 预约" }));
    const base = "ssh -p 2222 alice+devpod+hpc@gw.example.com";
    expect(dialog.getByText(`${base} help`)).toBeTruthy();
    expect(dialog.getByText(/共同空闲时段.*预约记录和 Credit 消耗/)).toBeTruthy();
    expect(dialog.queryByText("常用提示词")).toBeNull();
    expect(dialog.queryByRole("link", { name: "下载 Skill" })).toBeNull();
    fireEvent.click(dialog.getByRole("button", { name: "复制命令" }));
    expect(writeText).toHaveBeenLastCalledWith(`${base} help`);
    await dialog.findByRole("button", { name: "已复制" });
    expect(dialog.getByRole("link", { name: /账号与凭证/ }).getAttribute("href")).toBe("/settings");
    expect(dialog.getByText("请勿发送私钥。")).toBeTruthy();
    fireEvent.click(dialog.getByRole("button", { name: "关闭" }));
    expect(screen.queryByRole("dialog", { name: "CLI 预约" })).toBeNull();
  });

  it("updates the CLI help command when switching gateways and omits the cluster suffix", async () => {
    stubFetch(stubs);
    const { quota, usage } = stubMe();
    const me = stubMe({ cli: "dp", ssh: { host: "", port: 22 }, clusters: {
      alpha: { quota, usage, ssh: { host: "first.example", port: 22, loginSuffix: "alpha" } },
      beta: { quota, usage, ssh: { host: "second.example", port: 2022 } },
    } });
    renderWithProviders(<CreditReservationsPage />, { me });
    fireEvent.click(await screen.findByRole("button", { name: "CLI 预约" }));
    const dialog = within(screen.getByRole("dialog", { name: "CLI 预约" }));
    expect(dialog.getByText("ssh alice+dp@first.example help")).toBeTruthy();
    fireEvent.change(dialog.getByRole("combobox"), { target: { value: "1" } });
    expect(dialog.getByText("ssh -p 2022 alice+dp@second.example help")).toBeTruthy();
    expect(dialog.queryByText("ssh alice+dp@first.example help")).toBeNull();
  });

  it("does not offer unusable instructions when SSH CLI is disabled", async () => {
    stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    fireEvent.click(await screen.findByRole("button", { name: "CLI 预约" }));
    expect(screen.getByText(/没有可用的 SSH/)).toBeTruthy();
    expect(screen.queryByText("复制命令")).toBeNull();
  });

  it("uses the server's custom credit policy in the guide", async () => {
    const creditPolicy = {
      ...rules.creditPolicy, weeklyUnits: 37 * 512, validityDays: 14, dailyOpen: 17, workingStart: 9, workingEnd: 20,
      priorityAdvanceSeconds: 36 * 3600, openAdvanceSeconds: 3 * 3600,
    };
    const custom = {
      ...rules, creditPolicy, creditFullRefundSeconds: 4 * 3600, creditPartialRefundRatio: 0.625,
      creditHours: creditHours.map((h) => ({ ...h, gpuUnits: h.gpuUnits * 2, wholeUnits: h.cpuUnits + h.gpuUnits * 2 })),
    };
    stubCredit({ ...stubs, "/api/reservations/credit/rules": custom });
    renderWithProviders(<CreditReservationsPage />);
    fireEvent.click(await screen.findByRole("button", { name: "预约指南" }));
    const guide = await screen.findByRole("dialog", { name: "预约指南" });
    const text = guide.textContent?.replace(/\s+/g, "");
    for (const value of ["37Credit", "14天", "17:00", "36小时", "3小时", "6.75Credit", "4小时", "62.5%"]) expect(text).toContain(value);
    expect(within(guide).getAllByRole("definition").map((el) => el.textContent)).toEqual([
      "周一至周五 09:00 至 20:00", "周一至周四 20:00 至次日 09:00", "周五 20:00 至下周一 09:00",
    ]);
    const gpu = within(guide).getByRole("row", { name: /GPU only/ });
    expect(within(gpu).getAllByRole("cell").map((cell) => cell.textContent)).toEqual(["1.5", "0.375"]);
  });

  it("shows the shared balance and cumulative usage without a details dialog on the booking page", async () => {
    stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    const summary = within(await screen.findByRole("region", { name: "机时额度" }));
    expect(screen.getByRole("heading", { level: 1, name: "节点预约（Credit）" })).toBeTruthy();
    expect(summary.getByText("25.002")).toBeTruthy();
    expect(summary.getByText("累计已使用")).toBeTruthy();
    expect(summary.getByText("9.25")).toBeTruthy();
    expect(summary.queryByText("本周已使用")).toBeNull();
    expect(summary.queryByText("0.5")).toBeNull();
    expect(await summary.findByText(/alpha、beta 共享/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Credit 详情" })).toBeNull();
  });

  it("navigates between booking and personal history and loads inline credit details only on the latter", async () => {
    const calls = stubCredit({
      ...stubs,
      "/api/reservations": { items: [], credit },
      "/api/reservations/credit/history": { items: [r] },
    });
    renderWithProviders(
      <Routes>
        <Route path="/reservations/credit" element={<CreditReservationsPage />} />
        <Route path="/reservations/credit/mine" element={<CreditReservationsPage view="mine" />} />
      </Routes>,
      { route: "/reservations/credit" },
    );
    await screen.findByRole("form", { name: "本次预约" });
    const mine = await screen.findByRole("link", { name: "我的预约与额度" });
    expect(mine.getAttribute("href")).toBe("/reservations/credit/mine");
    expect(screen.queryByRole("region", { name: "我的预约" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Credit 详情" })).toBeNull();
    const historyCalls = () => calls.filter((c) => c.url.pathname === "/api/reservations/credit/history");
    expect(historyCalls()).toHaveLength(0);
    fireEvent.click(mine);
    await screen.findByRole("heading", { level: 1, name: "我的预约与额度" });
    const history = within(await screen.findByRole("region", { name: "我的预约" }));
    expect(await history.findByRole("button", { name: "修改" })).toBeTruthy();
    // (the history is credit's own route: no ?mode=)
    expect(screen.queryByRole("form", { name: "本次预约" })).toBeNull();
    expect(screen.queryByRole("region", { name: "选择预约节点" })).toBeNull();
    expect(screen.queryByRole("slider", { name: "浏览预约时段" })).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    const summary = within(await screen.findByRole("region", { name: "机时额度" }));
    expect(summary.getByText("25.002")).toBeTruthy();
    const details = within(await screen.findByRole("region", { name: "Credit 详情" }));
    expect(details.getByText("0.002")).toBeTruthy();
    expect(details.queryByRole("navigation")).toBeNull();
    expect(screen.queryByText("近期收支")).toBeNull();
    expect(screen.queryByText("-0.5 Credit")).toBeNull();
    expect(calls.find((c) => c.url.pathname.endsWith("/account"))?.url.searchParams.get("entries")).toBe("live");
    const back = screen.getByRole("link", { name: "去预约" });
    expect(back.getAttribute("href")).toBe("/reservations/credit");
    fireEvent.click(back);
    expect(await screen.findByRole("form", { name: "本次预约" })).toBeTruthy();
    expect(screen.queryByRole("region", { name: "我的预约" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Credit 详情" })).toBeNull();
  });

  it("pages grants by expiry independently of personal reservations", async () => {
    const grants = Array.from({ length: 43 }, (_, i) => ({
      issuedAt: new Date(midnight - i * HOUR).toISOString(),
      expiresAt: new Date(midnight + (48 - i) * HOUR).toISOString(),
      remainingUnits: (43 - i) * 512,
    }));
    const calls = stubCredit({
      ...stubs,
      "/api/reservations/credit/account": { ...account, grants },
      "/api/reservations/credit/history": (url: URL) => url.searchParams.has("cursor")
        ? { items: [r] }
        : { items: Array.from({ length: 10 }, (_, i) => ({ ...r, id: `id-${i}`, bookingId: `order-${i}` })), next: "page/2" },
    });
    renderMine();
    const batches = within(await screen.findByRole("region", { name: "Credit 详情" }));
    const history = within(await screen.findByRole("navigation", { name: "预约翻页" }));
    const previous = batches.getByRole("button", { name: "上一页" }) as HTMLButtonElement;
    const next = batches.getByRole("button", { name: "下一页" }) as HTMLButtonElement;
    const amounts = () => batches.getAllByRole("row").slice(1).map((row) => Number(row.lastElementChild?.textContent));
    expect(previous.disabled).toBe(true);
    for (let page = 1; page <= 8; page++) {
      expect(batches.getByText(`第 ${page} 页`)).toBeTruthy();
      expect(amounts()).toEqual(Array.from({ length: 5 }, (_, i) => (page - 1) * 5 + i + 1));
      fireEvent.click(next);
    }
    expect(amounts()).toEqual([41, 42, 43]);
    expect(next.disabled).toBe(true);
    fireEvent.click(previous);
    expect(batches.getByText("第 8 页")).toBeTruthy();
    expect(history.getByText("第 1 页")).toBeTruthy();
    expect(calls.filter((c) => c.url.pathname.endsWith("/account"))).toHaveLength(1);
  });

  it("paginates personal Credit reservations five at a time without stacking rows or selections", async () => {
    const items = Array.from({ length: 11 }, (_, i) => ({ ...r, id: `id-${i}`, bookingId: `order-${i}`, node: `n${i + 1}` }));
    const calls = stubCredit({
      ...stubs,
      "/api/reservations": { items: [], credit },
      "/api/reservations/credit/history": (url: URL) =>
        url.searchParams.get("cursor") === "page/2" ? { items: items.slice(10) } : { items: items.slice(0, 10), next: "page/2" },
    });
    renderMine();
    const history = within(await screen.findByRole("region", { name: "我的预约" }));
    const next = await history.findByRole("button", { name: "下一页" });
    expect(history.getAllByRole("checkbox")).toHaveLength(5);
    fireEvent.click(history.getAllByRole("checkbox")[0]);
    expect(history.getByRole("button", { name: "取消或提前释放所选（1）" })).toBeTruthy();
    fireEvent.click(history.getAllByRole("checkbox")[1]);
    expect(history.getByRole("button", { name: "取消或提前释放所选（2）" })).toBeTruthy();
    fireEvent.click(next);
    expect(history.getByText("alpha/n6")).toBeTruthy();
    expect(history.getAllByRole("checkbox")).toHaveLength(5);
    expect(history.queryByRole("button", { name: /取消或提前释放所选/ })).toBeNull();
    fireEvent.click(next);
    expect(history.getByText("alpha/n11")).toBeTruthy();
    expect(history.getAllByRole("checkbox")).toHaveLength(1);
    expect((history.getByRole("button", { name: "下一页" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(history.getByRole("button", { name: "上一页" }));
    expect(history.getByText("alpha/n6")).toBeTruthy();
    fireEvent.click(history.getByRole("button", { name: "上一页" }));
    expect(history.getByText("alpha/n1")).toBeTruthy();
    expect(history.getAllByRole("checkbox")).toHaveLength(5);
    expect(history.queryByRole("button", { name: /取消或提前释放所选/ })).toBeNull();
    const pages = calls.filter((c) => c.url.pathname === "/api/reservations/credit/history");
    expect(pages.length).toBeGreaterThanOrEqual(2);
    expect(pages.every((c) => c.url.searchParams.get("limit") === "10")).toBe(true);
  });

  it("groups nodes across history pages before paginating orders and keeps actions per node", async () => {
    const other = { ...r, cluster: "beta", id: "r2", paidUnits: 256 };
    const singles = Array.from({ length: 10 }, (_, i) => ({
      ...r, node: `single-${i}`, id: `single-${i}`, bookingId: i < 2 ? undefined : `order-${i}`,
    }));
    const calls = stubCredit({
      ...stubs,
      "/api/reservations/credit/history": (url: URL) => url.searchParams.has("cursor")
        ? { items: [singles[9], other] }
        : { items: [r, ...singles.slice(0, 9)], next: "page/2" },
      "POST /api/reservations/credit/quote": { refundUnits: 256 },
    });
    renderMine();
    const history = within(await screen.findByRole("region", { name: "我的预约" }));
    const order = await history.findByRole("button", { name: "2 个节点" });
    expect(order.getAttribute("aria-expanded")).toBe("false");
    expect(history.getAllByRole("row")).toHaveLength(6);
    expect(within(order.closest("tr")!).getByText("2")).toBeTruthy();
    expect(history.queryByText("beta/n1")).toBeNull();
    fireEvent.click(order);
    expect(history.getAllByRole("row")).toHaveLength(8);
    const beta = within(history.getByText("beta/n1").closest("tr")!);
    expect(beta.getByText("0.5")).toBeTruthy();
    expect(beta.getByRole("button", { name: "修改" })).toBeTruthy();
    fireEvent.click(beta.getByRole("checkbox"));
    expect(history.getByRole("button", { name: "取消或提前释放所选（1）" })).toBeTruthy();
    fireEvent.click(history.getByRole("button", { name: "收起" }));
    expect(history.queryByRole("button", { name: /取消或提前释放所选/ })).toBeNull();
    fireEvent.click(history.getByRole("button", { name: "下一页" }));
    expect(history.getAllByRole("row")).toHaveLength(6);
    expect(history.getByText("alpha/single-4")).toBeTruthy();
    fireEvent.click(history.getByRole("button", { name: "上一页" }));
    fireEvent.click(history.getByRole("button", { name: "展开" }));
    fireEvent.click(within(history.getByText("beta/n1").closest("tr")!).getByRole("button", { name: "取消预约" }));
    await screen.findByText("预计返还 0.5 Credit");
    expect(quoted(calls)).toMatchObject({ id: "r2", targets: [{ cluster: "beta", node: "n1" }], release: true });
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
  });

  it("combines a running node with its archived sibling, reusing only settled pages on refresh", async () => {
    const old = { ...r, id: "old", node: "n2", resourceType: "cpu", phase: "Cancelled", paidUnits: 0, end: now };
    let paidUnits = 768;
    const calls = stubCredit({
      ...stubs,
      "/api/reservations/credit/history": (url: URL) => url.searchParams.has("cursor")
        ? { items: [old, { ...old, mine: false }, { ...old, cluster: "gamma" }] }
        : { items: [{ ...r, phase: "Active", start: now, paidUnits }], next: "archive" },
    });
    const { client } = renderMine();
    const history = within(await screen.findByRole("region", { name: "我的预约" }));
    await history.findByText("2 个节点");
    expect(history.getByText("多种资源")).toBeTruthy();
    expect(history.getByText("多个时段")).toBeTruthy();
    expect(history.getByText("进行中 1")).toBeTruthy();
    expect(history.getByText("已取消 1")).toBeTruthy();
    expect(history.getByText("1.5")).toBeTruthy();
    paidUnits = 512;
    await client.invalidateQueries({ queryKey: ["reservations", "mine", "credit"] });
    expect(await history.findByText("1")).toBeTruthy();
    expect(calls.filter((c) => c.url.searchParams.get("cursor") === "archive")).toHaveLength(1);
    fireEvent.click(history.getByText("展开"));
    expect(history.getAllByRole("checkbox")).toHaveLength(1);
    expect(history.getByRole("button", { name: "提前释放" })).toBeTruthy();
    expect(history.getByRole("button", { name: "详情" })).toBeTruthy();
  });

  it.each([
    { totalUsedUnits: undefined, display: "—" },
    { totalUsedUnits: 0, display: "0" },
  ])("shows $display for cumulative usage of $totalUsedUnits without substituting weekly usage", async ({ totalUsedUnits, display }) => {
    stubCredit({ ...stubs, "/api/reservations/credit/account": { ...account, totalUsedUnits } });
    renderWithProviders(<CreditReservationsPage />);
    const summary = within(await screen.findByRole("region", { name: "机时额度" }));
    expect(summary.getByText(display)).toBeTruthy();
    expect(summary.queryByText("0.5")).toBeNull();
    expect(summary.queryByText(/NaN/)).toBeNull();
  });

  it("books a partial share in one cluster with no node choice and at least four CPU cores", async () => {
    const calls = stubFetch({
      ...stubs,
      "POST /api/reservations/credit/book": { items: [{ ...r, cluster: "beta", resourceType: "partial-cpu", quantity: 4, cpu: 4, memoryMiB: 2048, gpu: 0 }] },
    });
    renderWithProviders(<CreditReservationsPage />);
    fireEvent.click(await screen.findByRole("button", { name: "部分预约" }));
    expect(screen.queryByRole("checkbox", { name: "alpha/n1" })).toBeNull();
    fireEvent.change(selectTime("预约集群"), { target: { value: "beta" } });
    expect(selectTime("GPU 数量").options).toHaveLength(4);
    fireEvent.change(selectTime("部分预约资源"), { target: { value: "partial-cpu" } });
    expect(Array.from(selectTime("CPU 核数").options, (o) => Number(o.value))).toEqual(Array.from({ length: 29 }, (_, i) => 4 + i));
    expect(screen.getByText(/按剩余额度自动补齐/)).toBeTruthy();
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认部分预约" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    fireEvent.click(submit);
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!)).toMatchObject({
      targets: [{ cluster: "beta", node: "" }], resourceType: "partial-cpu", quantity: 4, quoteId: "q1",
    });
    expect(await screen.findByText(/已分配 beta.*2048 MiB/)).toBeTruthy();
  });

  it("edits a partial booking on its assigned node and quotes the new quantity", async () => {
    const b = { ...r, resourceType: "partial-cpu", quantity: 4, cpu: 4, gpu: 0, purpose: "test" };
    const calls = stubCredit({
      ...stubs,
      "/api/reservations": { items: [b], credit },
      "PATCH /api/clusters/alpha/reservations/credit/bookings/r1": b,
    });
    renderMine();
    fireEvent.click(await screen.findByRole("button", { name: "修改" }));
    fireEvent.change(selectTime("部分预约资源"), { target: { value: "partial-gpu" } });
    fireEvent.change(selectTime("GPU 数量"), { target: { value: "2" } });
    const save = screen.getByRole("button", { name: "保存" }) as HTMLButtonElement;
    await waitFor(() => expect(save.disabled).toBe(false));
    expect(quoted(calls)).toMatchObject({ targets: [{cluster: "alpha", node: "n1"}], id: "r1", quantity: 2, resourceType: "partial-gpu" });
    fireEvent.click(save);
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "PATCH")!.body!)).toMatchObject({ quantity: 2, resourceType: "partial-gpu", quoteId: "q1" });
  });

  it("offers only release for an active partial order", async () => {
    stubCredit({ ...stubs, "/api/reservations": { items: [{ ...r, resourceType: "partial-cpu", quantity: 4, cpu: 4, phase: "Active", start: "2026-11-12T02:00:00Z" }], credit } });
    renderMine();
    expect(await screen.findByRole("button", { name: "提前释放" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "修改" })).toBeNull();
  });

  it("quotes and makes one multi-cluster order, even for identically named nodes", async () => {
    const calls = stubCredit({
      ...stubs,
      "POST /api/reservations/credit/quote": { ...quote, balanceUnits: 1, channel: "open", chargeUnits: 1, costUnits: 768 },
    });
    renderWithProviders(<CreditReservationsPage />);
    const schedule = within(await screen.findByRole("region", { name: "选择预约节点" }));
    await schedule.findByRole("checkbox", { name: "alpha/n1" });
    const form = screen.getByRole("form", { name: "本次预约" });
    expect(schedule.queryByRole("radio")).toBeNull();
    expect(within(form).getAllByRole("radio").map((v) => (v as HTMLInputElement).value)).toEqual(["gpu", "cpu", "whole"]);
    expect(resourceRadio("GPU only").checked).toBe(true);
    expect(schedule.queryAllByRole("checkbox", { checked: true })).toHaveLength(0);
    expect(selectTime("开始").value).toBe(String(midnight + 10 * HOUR));
    expect(selectTime("结束").value).toBe(String(midnight + 11 * HOUR));
    await selectNode("alpha/n1");
    await selectNode("beta/n1");
    expect(screen.queryByLabelText("自定义卡数")).toBeNull();
    const submit = screen.getByRole("button", { name: "确认预约 · 2 台" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    expect(await screen.findByText(/开放预约将扣除剩余额度/)).toBeTruthy();
    expect(screen.getByText("1.5 Credit")).toBeTruthy();
    const purpose = screen.getByLabelText<HTMLTextAreaElement>("用途");
    expect(screen.getByText("用途（必填）")).toBeTruthy();
    expect(purpose.rows).toBe(3);
    expect(purpose.placeholder).toBe("填写预约算力的具体用途");
    expect(fireEvent.keyDown(purpose, { key: "Enter" })).toBe(false);
    expect(fireEvent.keyDown(purpose, { key: "Enter", shiftKey: true })).toBe(false);
    expect(fireEvent.keyDown(purpose, { key: "Enter", isComposing: true })).toBe(true);
    expect(purpose.required).toBe(true);
    expect(purpose.maxLength).toBe(200);
    expect(submit.disabled).toBe(true); // a quote can be previewed before filling in a purpose
    fireEvent.submit(form);
    fireEvent.change(purpose, { target: { value: " 　" } });
    expect(submit.disabled).toBe(true);
    fireEvent.submit(form);
    expect(ordered(calls)).toHaveLength(0);
    fireEvent.change(purpose, { target: { value: "  跑基准\n测试吞吐量  " } });
    expect(purpose.value).toBe("  跑基准 测试吞吐量  ");
    await waitFor(() => expect(submit.disabled).toBe(false));
    expect(quoted(calls).purpose).toBe("跑基准 测试吞吐量");
    fireEvent.click(submit);
    expect(ordered(calls)).toHaveLength(0);
    const review = orderDialog();
    for (const text of ["GPU only", "alpha/n1", "beta/n1", "跑基准 测试吞吐量", "开放预约", "1.5 Credit"]) {
      expect(review.getByText(text)).toBeTruthy();
    }
    expect(review.getByText(/11\/12 四 10:00 – 11:00/)).toBeTruthy();
    expect(review.getByText("0.002 Credit")).toBeTruthy();
    expect(review.getByText("0 Credit")).toBeTruthy();
    expect(review.getByText(/2 台 × 1 小时/)).toBeTruthy();
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    const body = JSON.parse(ordered(calls)[0].body!);
    expect(body).toEqual({
      targets: [{ cluster: "alpha", node: "n1" }, { cluster: "beta", node: "n1" }],
      start: "2026-11-12T02:00:00.000Z", end: "2026-11-12T03:00:00.000Z",
      resourceType: "gpu", purpose: "跑基准 测试吞吐量", requestId: expect.stringMatching(/^[0-9a-f]{32}$/), quoteId: "q1",
    });
    expect(calls.filter((c) => c.url.pathname.endsWith("/book") || (c.method === "POST" && c.url.pathname.endsWith("/reservations")))).toHaveLength(1);
    const reads = calls.filter((c) => c.method === "GET" && c.url.pathname === "/api/reservations");
    expect(reads.some((c) => c.url.searchParams.has("from"))).toBe(true);
    expect(reads.some((c) => c.url.pathname === "/api/reservations/credit/history")).toBe(false);
    expect(reads.every((c) => c.url.searchParams.get("mode") === "credit")).toBe(true);
  });

  it("toggles individual free GPU cells across clusters and quotes and submits all selected machines", async () => {
    const calls = stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("group", { name: "alpha/n1 的预约" });
    const a = slot("alpha", 11);
    const b = slot("beta", 11);
    mouseSelect(a);
    expect(a.getAttribute("aria-pressed")).toBe("true");
    expect(b.getAttribute("aria-pressed")).toBe("false");
    mouseSelect(b);
    expect(a.getAttribute("aria-pressed")).toBe("true");
    expect(b.getAttribute("aria-pressed")).toBe("true");
    mouseSelect(b);
    expect(a.getAttribute("aria-pressed")).toBe("true");
    expect(b.getAttribute("aria-pressed")).toBe("false");
    expect(screen.getByRole("button", { name: "确认预约 · 1 台" })).toBeTruthy();
    mouseSelect(b);
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 2 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    const order = {
      targets: [{ cluster: "alpha", node: "n1" }, { cluster: "beta", node: "n1" }],
      start: "2026-11-12T03:00:00.000Z", end: "2026-11-12T04:00:00.000Z", resourceType: "gpu",
    };
    expect(quoted(calls)).toMatchObject(order);
    fireEvent.click(submit);
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!)).toMatchObject({ ...order, quoteId: "q1" });
  });

  it.each(["drag", "duration button"])("retains a two-hour selection made via %s when adding a second machine in its last hour", async (method) => {
    stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("group", { name: "alpha/n1 的预约" });
    if (method === "drag") {
      mouseSelect(slot("alpha", 10), slot("alpha", 11));
    } else {
      fireEvent.click(slot("alpha", 10));
      fireEvent.click(screen.getByRole("button", { name: "2 小时" }));
    }
    expect(selectTime("结束").value).toBe(String(midnight + 12 * HOUR));
    if (method === "drag") mouseSelect(slot("beta", 11));
    else fireEvent.click(slot("beta", 11));
    expect(selectTime("开始").value).toBe(String(midnight + 10 * HOUR));
    expect(selectTime("结束").value).toBe(String(midnight + 12 * HOUR));
    for (const cluster of ["alpha", "beta"]) {
      expect(slot(cluster, 10).getAttribute("aria-pressed")).toBe("true");
      expect(slot(cluster, 11).getAttribute("aria-pressed")).toBe("true");
    }
    expect(screen.getByRole("button", { name: "确认预约 · 2 台" })).toBeTruthy();
  });

  it("labels the hourly headers by working time without a price, including evenings and weekends", async () => {
    stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    const slider = await screen.findByRole("slider", { name: "浏览预约时段" });
    expect(screen.getByRole("button", { name: /^11\/12\s*10:00\s*白天$/, pressed: true })).toBeTruthy();
    fireEvent.input(slider, { target: { value: "10" } });
    expect(screen.getByRole("button", { name: /^11\/12\s*20:00\s*白天$/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /^11\/12\s*21:00\s*夜间及周末$/ })).toBeTruthy();
    fireEvent.input(slider, { target: { value: "48" } });
    expect(screen.getByRole("button", { name: /^11\/14\s*10:00\s*夜间及周末$/ })).toBeTruthy();
  });

  it("browses the calendar by hour and returns to the selected nodes without changing the booking", async () => {
    const calls = stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    const slider = await screen.findByRole("slider", { name: "浏览预约时段" }) as HTMLInputElement;
    expect(slider.type).toBe("range");
    expect(slider.step).toBe("1");
    expect(slider.value).toBe("0"); // the current hour, 10:00 Beijing time
    expect(screen.queryByRole("button", { name: "现在" })).toBeNull();
    fireEvent.click(slot("alpha", 11));
    fireEvent.click(slot("beta", 11));
    fireEvent.click(screen.getByRole("button", { name: "2 小时" }));
    fillPurpose();

    fireEvent.input(slider, { target: { value: "13" } });
    expect(screen.getByRole("button", { name: /^11\/12\s*23:00/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /^11\/13\s*00:00/ })).toBeTruthy();

    fireEvent.input(slider, { target: { value: "24" } });
    const row = within(screen.getByRole("group", { name: "alpha/n1 的预约" }));
    expect(row.queryByRole("button", { name: /^alpha\/n1 · 11-12 11:00/ })).toBeNull();
    expect(row.getByRole("button", { name: /^alpha\/n1 · 11-13 10:00 · GPU ·/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /^明天/, pressed: true })).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "alpha/n1", checked: true })).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "beta/n1", checked: true })).toBeTruthy();
    expect(selectTime("开始").value).toBe(String(midnight + 11 * HOUR));
    expect(selectTime("结束").value).toBe(String(midnight + 13 * HOUR));

    fireEvent.click(screen.getByRole("button", { name: /^明天/ }));
    expect(slider.value).toBe("14"); // tomorrow at midnight
    expect(row.getByRole("button", { name: /^alpha\/n1 · 11-13 00:00 · GPU ·/ })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "回到所选时段" }));
    expect(slider.value).toBe("1");
    expect(screen.queryByRole("button", { name: "回到所选时段" })).toBeNull();
    for (const cluster of ["alpha", "beta"]) {
      expect(slot(cluster, 11).getAttribute("aria-pressed")).toBe("true");
      expect(slot(cluster, 12).getAttribute("aria-pressed")).toBe("true");
    }
    const submit = screen.getByRole("button", { name: "确认预约 · 2 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    fireEvent.click(submit);
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!)).toMatchObject({
      targets: [{ cluster: "alpha", node: "n1" }, { cluster: "beta", node: "n1" }],
      start: "2026-11-12T03:00:00.000Z", end: "2026-11-12T05:00:00.000Z",
    });
  });

  it("keeps CPU-only machines visible and submits a CPU order from two free CPU cells", async () => {
    const calls = stubCredit({ ...stubs, "/api/reservations": { items: [], credit: { ...credit, delta: true } }, "/api/reservations/credit/rules": { ...rules, clusters: ["alpha", "beta", "delta"] } });
    renderWithProviders(<CreditReservationsPage />);
    const cpuRow = within(await screen.findByRole("group", { name: "delta/n1 的预约" }));
    expect(screen.queryByLabelText("gamma/n1")).toBeNull();
    expect(cpuRow.queryByRole("button", { name: / · (GPU|整机) · / })).toBeNull();
    expect(slot("delta", 10, "CPU")).toBeTruthy();
    fireEvent.click(resourceRadio("整机"));
    expect(slot("delta", 10, "CPU")).toBeTruthy();
    fireEvent.click(resourceRadio("GPU only"));
    fireEvent.click(slot("alpha", 10, "CPU"));
    expect(resourceRadio("CPU only").checked).toBe(true);
    expect(slot("alpha", 10, "CPU").getAttribute("aria-pressed")).toBe("true");
    expect(slot("alpha", 10, "GPU").getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(slot("delta", 10, "CPU"));
    expect(slot("delta", 10, "CPU").getAttribute("aria-pressed")).toBe("true");
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 2 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    expect(quoted(calls).resourceType).toBe("cpu");
    fireEvent.click(submit);
    expect(orderDialog().getByText("CPU only")).toBeTruthy();
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!)).toMatchObject({
      resourceType: "cpu", targets: [{ cluster: "alpha", node: "n1" }, { cluster: "delta", node: "n1" }],
    });
  });

  it.each(["GPU only", "整机"])("does not carry a CPU-only node into a %s order", async (choice) => {
    const calls = stubCredit({ ...stubs, "/api/reservations": { items: [], credit: { ...credit, delta: true } }, "/api/reservations/credit/rules": { ...rules, clusters: ["alpha", "beta", "delta"] } });
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("group", { name: "delta/n1 的预约" });
    fireEvent.click(slot("delta", 11, "CPU"));
    expect(resourceRadio("CPU only").checked).toBe(true);
    fireEvent.click(slot("alpha", 11, "CPU"));
    expect(screen.getByRole("button", { name: "确认预约 · 2 台" })).toBeTruthy();
    fireEvent.click(resourceRadio(choice));
    expect(slot("delta", 11, "CPU").getAttribute("aria-pressed")).toBe("false");
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 1 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    expect(quoted(calls)).toMatchObject({
      resourceType: choice === "整机" ? "whole" : "gpu", targets: [{ cluster: "alpha", node: "n1" }],
    });
  });

  it("disables a stale quote when the period changes, shows conflicts and offers no empty time", async () => {
    const calls = stubCredit({
      ...stubs,
      "POST /api/reservations/credit/quote": (_: URL, init?: RequestInit) => Date.parse(JSON.parse(String(init?.body)).end) > midnight + 11 * HOUR
        ? new Response(JSON.stringify({ code: "CONFLICT", message: "GPU 已被预约" }), { status: 409 }) : quote,
    });
    renderWithProviders(<CreditReservationsPage />);
    await selectNode("alpha/n1");
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 1 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    for (const name of ["开始", "结束"]) {
      expect(Array.from(selectTime(name).options).every((o) => Number(o.value) > 0)).toBe(true);
    }
    fireEvent.change(selectTime("结束"), { target: { value: String(midnight + 12 * HOUR) } });
    expect(submit.disabled).toBe(true);
    expect(await screen.findByText("GPU 已被预约")).toBeTruthy();
    fireEvent.click(submit);
    expect(submit.disabled).toBe(true);
    expect(ordered(calls)).toHaveLength(0);
  });

  it("previews a shortened credit order without a purpose but requires one to save the change", async () => {
    const calls = stubCredit({
      ...stubs,
      "/api/reservations": { items: [r], credit },
      "POST /api/reservations/credit/quote": { ...quote, refundUnits: 384, chargeUnits: 0, costUnits: 0 },
      "PATCH /api/clusters/alpha/reservations/credit/bookings/r1": r,
    });
    renderMine();
    fireEvent.click(await screen.findByRole("button", { name: "修改" }));
    const d = within(await screen.findByRole("dialog"));
    fireEvent.change(input(d, "结束"), { target: { value: "2026-11-12T13:00" } });
    expect(await d.findByText("0.75 Credit")).toBeTruthy();
    const save = d.getByRole("button", { name: "保存" }) as HTMLButtonElement;
    const purpose = input(d, "用途");
    expect(purpose.required).toBe(true);
    expect(purpose.maxLength).toBe(200);
    expect(save.disabled).toBe(true);
    fireEvent.change(purpose, { target: { value: "  " } });
    expect(save.disabled).toBe(true);
    fireEvent.change(purpose, { target: { value: "  模型评估  " } });
    await waitFor(() => expect(save.disabled).toBe(false));
    expect(quoted(calls).purpose).toBe("模型评估");
    fireEvent.click(save);
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.url.pathname).toBe("/api/clusters/alpha/reservations/credit/bookings/r1"));
    expect(JSON.parse(calls.find((c) => c.method === "PATCH")!.body!)).toEqual({ end: "2026-11-12T05:00:00.000Z", purpose: "模型评估", resourceType: "gpu", quoteId: "q1" });
  });

  it("cannot clear a credit purpose, even when editing the purpose alone", async () => {
    const calls = stubCredit({
      ...stubs, "/api/reservations": { items: [{ ...r, purpose: "训练" }], credit },
      "PATCH /api/clusters/alpha/reservations/credit/bookings/r1": r,
    });
    renderMine();
    fireEvent.click(await screen.findByRole("button", { name: "修改" }));
    const d = within(await screen.findByRole("dialog"));
    const purpose = input(d, "用途");
    const save = d.getByRole("button", { name: "保存" }) as HTMLButtonElement;
    expect(purpose.value).toBe("训练");
    fireEvent.change(purpose, { target: { value: " " } });
    expect(save.disabled).toBe(true);
    fireEvent.submit(purpose.form!);
    expect(calls.some((c) => c.method === "PATCH")).toBe(false);
    fireEvent.change(purpose, { target: { value: "　新用途\n微调 " } });
    fireEvent.click(save);
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe('{"purpose":"新用途 微调"}'));
  });

  it("does not show a basic order in Credit history after a switch", async () => {
    const basicRow = { ...r, resourceType: undefined, channel: undefined, paidUnits: undefined, bookingId: undefined };
    stubCredit({ ...stubs, "/api/reservations": { items: [basicRow], credit } });
    renderMine();
    expect(await screen.findByText("暂无配额预约")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "修改" })).toBeNull();
  });

  it("lists each partial holder and their resource in the selected node-hour, keeping single bookings directly clickable", async () => {
    const gpu = { ...r, displayName: "小艾", resourceType: "partial-gpu", gpu: 2, cpu: 39, quantity: 2 };
    const cpu = {
      ...r, id: "cpu", user: "bob", mine: false, canManage: false, resourceType: "partial-cpu",
      cpu: 8, gpu: 0, quantity: 8, end: "2026-11-12T05:00:00Z",
    };
    const other = { ...cpu, cluster: "beta", id: "other", user: "carol" };
    stubCredit({ ...stubs, "/api/reservations": { items: [cpu, gpu, other], credit } });
    renderWithProviders(<CreditReservationsPage />);
    const cell = await screen.findByRole("button", { name: /^alpha\/n1 · 11-12 12:00 · 2人部分预约/ });
    expect(cell.textContent).toBe("2人部分预约");
    fireEvent.click(cell);
    const list = within(await screen.findByRole("dialog", { name: "alpha/n1 · 2人部分预约" }));
    expect(list.getAllByRole("listitem")).toHaveLength(2);
    expect(list.getByRole("button", { name: /小艾（alice）.*2 张 GPU/ })).toBeTruthy();
    fireEvent.click(list.getByRole("button", { name: /bob.*8 核 CPU/ }));
    const details = within(await screen.findByRole("dialog", { name: /bob 的预约/ }));
    expect(details.getByText("部分 CPU · 8 核")).toBeTruthy();
    expect(details.queryByRole("button", { name: "修改…" })).toBeNull();
    fireEvent.click(details.getByRole("button", { name: "关闭" }));
    const single = screen.getByRole("button", { name: /^alpha\/n1 · 11-12 13:00 · 部分预约/ });
    expect(single.textContent).toBe("小艾部分预约");
    fireEvent.click(single);
    expect(await screen.findByRole("dialog", { name: /我的预约/ })).toBeTruthy();
  });

  it("shows both owners in the same hour and keeps booked whole machines as one cell", async () => {
    const gpu = { ...r, displayName: "小艾", purpose: "模型训练" };
    const cpu = { ...r, id: "cpu", user: "bob", displayName: "小博", resourceType: "cpu", mine: false, canManage: false, channel: "open", purpose: "数据处理" };
    const whole = { ...r, id: "whole", cluster: "beta", user: "carol", displayName: "  ", resourceType: "whole", mine: false, canManage: false, purpose: "跑基准" };
    stubCredit({ ...stubs, "/api/reservations": { items: [cpu, whole, gpu], credit } });
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("group", { name: "alpha/n1 的预约" });
    const halves = screen.getAllByRole("button", { name: /^alpha\/n1 · 11-12 12:00 ·/ });
    expect(halves.map((b) => b.textContent)).toEqual(["小艾", "小博"]);
    expect(halves.map((b) => b.title)).toEqual(["优先预约 · 模型训练", "开放预约 · 数据处理"]);
    fireEvent.pointerOver(halves[1]);
    expect(screen.getByText("开放预约 · 数据处理")).toBeTruthy();
    expect(halves.map((b) => b.getAttribute("aria-label"))).toEqual([
      "alpha/n1 · 11-12 12:00 · GPU · 0.75 Credit · 小艾（alice） 已预约",
      "alpha/n1 · 11-12 12:00 · CPU · 0.25 Credit · 小博（bob） 已预约",
    ]);
    const full = screen.getAllByRole("button", { name: /^beta\/n1 · 11-12 12:00 ·/ });
    expect(full).toHaveLength(1);
    expect(full[0].title).toBe("优先预约 · 跑基准");
    expect(within(full[0]).getByText("carol")).toBeTruthy();
    expect(full[0].getAttribute("aria-label")).toContain("整机 · 1 Credit · carol 已预约");
    fireEvent.click(halves[1]);
    const details = within(await screen.findByRole("dialog"));
    expect(details.getByText("小博（bob）")).toBeTruthy();
    expect(details.getByText("CPU only")).toBeTruthy();
    expect(details.queryByRole("region", { name: "收支明细" })).toBeNull();
  });

  it("shows only my selected node’s transactions when opening a multi-node order from the calendar", async () => {
    const charge = account.entries[0];
    const entries = [{ ...charge, node: "n2" }, { ...charge, cluster: "beta" }, { ...charge, bookingId: "other" }, charge];
    stubFetch({
      ...stubs,
      "/api/reservations": { items: [r], credit },
      "/api/reservations/credit/account": { ...account, entries },
    });
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("group", { name: "alpha/n1 的预约" });
    fireEvent.click(slot("alpha", 12));
    const ledger = within(await screen.findByRole("region", { name: "收支明细" }));
    expect(await ledger.findByText("-0.5 Credit")).toBeTruthy();
    expect(ledger.getAllByRole("listitem")).toHaveLength(1);
  });

  it("merges a whole-machine selection without hiding other machines' simultaneous GPU and CPU bookings", async () => {
    const cpu = { ...r, id: "cpu", user: "bob", resourceType: "cpu", mine: false };
    stubCredit({ ...stubs, "/api/reservations": { items: [r, cpu], credit } });
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("group", { name: "beta/n1 的预约" });
    fireEvent.click(resourceRadio("CPU only"));
    fireEvent.click(slot("beta", 12, "GPU"));
    expect(resourceRadio("GPU only").checked).toBe(true);
    fireEvent.click(resourceRadio("整机"));
    expect(screen.getAllByRole("button", { name: /^beta\/n1 · 11-12 12:00 ·/ })).toHaveLength(1);
    expect(slot("beta", 12, "整机").getAttribute("aria-pressed")).toBe("true");
    expect(slot("alpha", 12, "GPU").getAttribute("aria-label")).toContain("alice 已预约");
    expect(slot("alpha", 12, "CPU").getAttribute("aria-label")).toContain("bob 已预约");
  });

  it("selects a whole free machine when the order is already set to whole", async () => {
    const calls = stubFetch(stubs);
    renderWithProviders(<CreditReservationsPage />);
    const row = within(await screen.findByRole("group", { name: "alpha/n1 的预约" }));
    fireEvent.click(resourceRadio("整机"));
    fireEvent.click(row.getAllByRole("button", { name: /^alpha\/n1 · 11-12 11:00 ·/ })[0]);
    expect(resourceRadio("整机").checked).toBe(true);
    expect(slot("alpha", 11, "整机").getAttribute("aria-pressed")).toBe("true");
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 1 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    expect(quoted(calls)).toMatchObject({ resourceType: "whole", targets: [{ cluster: "alpha", node: "n1" }] });
    fireEvent.click(submit);
    expect(orderDialog().getByText("整机")).toBeTruthy();
    fireEvent.click(orderDialog().getByRole("button", { name: "取消" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(ordered(calls)).toHaveLength(0);
    expect((screen.getByLabelText("用途") as HTMLTextAreaElement).value).toBe("跑基准");
    expect(slot("alpha", 11, "整机").getAttribute("aria-pressed")).toBe("true");
  });

  it("shows the remaining price and accepts a cheaper current hour during review", async () => {
    const hours = creditHours.map((h, i) => i === 10 ? { ...h, remaining: { gpuUnits: 320, cpuUnits: 107, wholeUnits: 427 } } : h);
    let current = { ...quote, prorated: true, costUnits: 320, chargeUnits: 320 };
    const calls = stubCredit({
      ...stubs, "/api/reservations/credit/rules": { ...rules, creditHours: hours },
      "POST /api/reservations/credit/quote": () => current,
    });
    const { client } = renderWithProviders(<CreditReservationsPage />);
    await selectNode("alpha/n1");
    expect(slot("alpha", 10).getAttribute("aria-label")).toContain("0.625 Credit");
    expect(slot("alpha", 11).getAttribute("aria-label")).toContain("0.75 Credit");
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 1 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    fireEvent.click(submit);
    expect(orderDialog().getByText(/按提交时的剩余时间计费/)).toBeTruthy();
    current = { ...current, quoteId: "q2", chargeUnits: 318, costUnits: 318 };
    await client.invalidateQueries({ queryKey: ["reservations", "quote"] });
    await waitFor(() => expect((orderDialog().getByRole("button", { name: "确认提交" }) as HTMLButtonElement).disabled).toBe(false));
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!).quoteId).toBe("q1");
  });

  it("requires a fresh confirmation when the quote changes during review", async () => {
    let current = quote;
    const calls = stubCredit({ ...stubs, "POST /api/reservations/credit/quote": () => current });
    const { client } = renderWithProviders(<CreditReservationsPage />);
    await selectNode("alpha/n1");
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 1 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    fireEvent.click(submit);
    expect(orderDialog().getByText("优先预约")).toBeTruthy();
    current = { ...quote, quoteId: "q2", chargeUnits: 256, balanceUnits: 256, channel: "open" };
    await client.invalidateQueries({ queryKey: ["reservations", "quote"] });
    expect(await orderDialog().findByRole("alert")).toBeTruthy();
    expect((orderDialog().getByRole("button", { name: "确认提交" }) as HTMLButtonElement).disabled).toBe(true);
    confirmOrder();
    expect(ordered(calls)).toHaveLength(0);
    fireEvent.click(orderDialog().getByRole("button", { name: "取消" }));
    fireEvent.click(submit);
    expect(orderDialog().getByText("0.5 Credit")).toBeTruthy();
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!).quoteId).toBe("q2");
  });

  it("allows a CPU order alongside a booked GPU but blocks conflicting GPU and whole-machine orders", async () => {
    const calls = stubCredit({ ...stubs, "/api/reservations": { items: [r], credit } });
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("group", { name: "alpha/n1 的预约" });
    fireEvent.click(slot("alpha", 12, "GPU"));
    const details = within(await screen.findByRole("dialog"));
    expect(details.getByText("1.5 Credit")).toBeTruthy();
    fireEvent.click(details.getByRole("button", { name: "关闭" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.click(resourceRadio("整机"));
    fireEvent.click(slot("alpha", 12, "CPU"));
    expect(resourceRadio("CPU only").checked).toBe(true);
    fillPurpose();
    const submit = screen.getByRole("button", { name: "确认预约 · 1 台" }) as HTMLButtonElement;
    await waitFor(() => expect(submit.disabled).toBe(false));
    for (const choice of ["GPU only", "整机"]) {
      fireEvent.click(resourceRadio(choice));
      expect(screen.getByRole("alert").textContent).toContain("已有预约");
      expect(submit.disabled).toBe(true);
      expect(slot("alpha", 12, "GPU").getAttribute("aria-label")).toContain("alice 已预约");
      fireEvent.click(submit);
    }
    expect(ordered(calls)).toHaveLength(0);
    fireEvent.click(resourceRadio("CPU only"));
    await waitFor(() => expect(submit.disabled).toBe(false));
    fireEvent.click(submit);
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!)).toMatchObject({
      targets: [{ cluster: "alpha", node: "n1" }], resourceType: "cpu",
      start: "2026-11-12T04:00:00.000Z", end: "2026-11-12T05:00:00.000Z",
    });
  });

  it("previews the refund for cancelling the selected node without releasing it before confirmation", async () => {
    const calls = stubCredit({
      ...stubs, "/api/reservations": { items: [r], credit },
      "DELETE /api/clusters/alpha/reservations/credit/bookings/r1": new Response(null, {status: 204}),
      "POST /api/reservations/credit/quote": { ...quote, refundUnits: 672, chargeUnits: 0, costUnits: 0 },
    });
    renderMine();
    fireEvent.click(await screen.findByRole("button", { name: "取消预约" }));
    const d = within(await screen.findByRole("dialog"));
    await d.findByText(/预计返还/);
    expect(await d.findByText(/1\.313 Credit/)).toBeTruthy();
    const request = calls.find((c) => c.url.pathname === "/api/reservations/credit/quote");
    expect(JSON.parse(request!.body!)).toMatchObject({
      id: "r1", targets: [{ cluster: "alpha", node: "n1" }], release: true,
    });
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    fireEvent.click(d.getByRole("button", { name: "取消预约" }));
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE")).toBe(true));
    const cancelled = calls.find((c) => c.method === "DELETE")!;
    expect(Object.fromEntries(cancelled.url.searchParams)).toMatchObject({
      expectedStart: r.start, expectedEnd: r.end, expectedPhase: r.phase, expectedResourceType: r.resourceType,
    });
  });

  it("refreshes history, balance and ledger after releasing a running reservation on the personal page", async () => {
    const active = { ...r, phase: "Active", start: "2026-11-12T02:00:00Z" };
    const charge = { ...account.entries[0], deltaUnits: -768 };
    const refund = { ...charge, reason: "refund", deltaUnits: 512 };
    let released = false;
    const calls = stubCredit({
      ...stubs,
      "/api/reservations": () => ({ items: released ? [{ ...active, phase: "Cancelled", paidUnits: 256, entries: [charge, refund] }] : [active], credit }),
      "/api/reservations/credit/account": () => released ? { ...account, balanceUnits: 13313, entries: [] } : account,
      "POST /api/reservations/credit/quote": { refundUnits: refund.deltaUnits },
      "DELETE /api/clusters/alpha/reservations/credit/bookings/r1": () => {
        released = true;
        return new Response(null, { status: 204 });
      },
    });
    renderMine();
    const history = within(await screen.findByRole("region", { name: "我的预约" }));
    fireEvent.click(await history.findByRole("button", { name: "提前释放" }));
    const dialog = within(await screen.findByRole("dialog"));
    expect(await dialog.findByText("预计返还 1 Credit")).toBeTruthy();
    expect(released).toBe(false);
    fireEvent.click(dialog.getByRole("button", { name: "提前释放" }));
    expect(await history.findByText("已取消")).toBeTruthy();
    expect(calls.find((c) => c.method === "DELETE")?.url.searchParams.get("expectedPhase")).toBe("Active");
    expect(await within(screen.getByRole("region", { name: "机时额度" })).findByText("26.002")).toBeTruthy();
    fireEvent.click(history.getByRole("button", { name: "详情" }));
    const ledger = within(await screen.findByRole("region", { name: "收支明细" }));
    expect(ledger.getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "11-12 10:10:00扣费-1.5 Credit", "11-12 10:10:00退款+1 Credit",
    ]);
    expect(within(screen.getByRole("dialog")).getByText("0.5 Credit")).toBeTruthy();
  });

  it("disables cancellation when the live schedule changes under the dialog", async () => {
    stubCredit({ ...stubs, "/api/reservations": { items: [r], credit } });
    const { client } = renderMine();
    fireEvent.click(await screen.findByRole("button", { name: "取消预约" }));
    const d = within(await screen.findByRole("dialog"));
    client.setQueriesData({ queryKey: ["reservations", "credit"] }, {
      items: [{...r, end: "2026-11-12T09:00:00Z"}], credit,
    });
    await d.findByText(/重新确认/);
    expect((d.getByRole("button", { name: "取消预约" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("uses the server calendar through the last hour when booking a week in advance", async () => {
    const extra = creditHours.map((h) => ({...h, start: new Date(Date.parse(h.start) + 96 * HOUR).toISOString()}));
    const calls = stubCredit({ ...stubs, "/api/reservations/credit/rules": { ...rules, creditHours: [...creditHours, ...extra] } });
    renderWithProviders(<CreditReservationsPage />);
    await screen.findByRole("combobox", { name: "结束" });
    const end = midnight + 192 * HOUR;
    expect(selectTime("结束").options[selectTime("结束").options.length - 1].value).toBe(String(end));
    expect(calls.find((c) => c.url.searchParams.has("to"))?.url.searchParams.get("to")).toBe(new Date(end).toISOString());
  });


  it("can book on another user's behalf with a redacted quote", async () => {
    const calls = stubCredit({
      ...stubs, "POST /api/reservations/credit/quote": { costUnits: 512, quoteId: "hidden" },
    });
    const me = stubMe({ permissions: { manageReservations: true, setReservable: false, viewAudit: false, disconnectSessions: false } });
    renderWithProviders(<CreditReservationsPage />, { me });
    await selectNode("alpha/n1");
    fireEvent.change(screen.getByLabelText("为谁预约"), { target: { value: "bob" } });
    fillPurpose();
    const form = within(screen.getByRole("form", { name: "本次预约" }));
    await form.findByText(/按预约人的余额结算/);
    expect(form.queryByText(/预计余额/)).toBeNull();
    fireEvent.click(form.getByRole("button", { name: "确认预约 · 1 台" }));
    expect(orderDialog().getByText("bob")).toBeTruthy();
    expect(orderDialog().getByText(/按预约人的余额结算/)).toBeTruthy();
    expect(orderDialog().queryByText("预计余额")).toBeNull();
    confirmOrder();
    await waitFor(() => expect(ordered(calls)).toHaveLength(1));
    expect(JSON.parse(ordered(calls)[0].body!)).toMatchObject({ user: "bob", quoteId: "hidden" });
  });
});
