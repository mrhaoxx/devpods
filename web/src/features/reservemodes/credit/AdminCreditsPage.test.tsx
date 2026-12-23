import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { renderWithProviders, stubFetch, stubMe } from "../../../test/render";
import { AdminCreditsPage } from "./AdminCreditsPage";

const account = {
  user: "bob", displayName: "小王", balanceUnits: 12416, totalUsedUnits: 384,
  grants: [{ issuedAt: "2026-11-08T16:00:00Z", expiresAt: "2026-12-06T16:00:00Z", remainingUnits: 12416 }],
};
const directory = { items: [account], total: 1, page: 1, pageSize: 10, weeklyUnits: 12800 };
const audit = "/api/admin/reservations/credit/users/bob/history";

describe("Credit 管理", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("pages and searches the user directory without loading order history", async () => {
    const calls = stubFetch({
      "/api/admin/reservations/credit/accounts": (url: URL) => url.searchParams.get("page") === "2"
        ? { ...directory, items: [{ ...account, user: "jim" }], total: 11, page: 2 }
        : { ...directory, total: 11 },
    });
    renderWithProviders(<AdminCreditsPage />, { me: stubMe({ admin: true }) });
    expect(await screen.findByText("24.25")).toBeTruthy();
    expect(screen.getByText("0.75")).toBeTruthy();
    fireEvent.click(screen.getByText("下一页"));
    await screen.findByText("jim");
    fireEvent.change(screen.getByLabelText("用户名或姓名"), { target: { value: "小王" } });
    fireEvent.click(screen.getByText("搜索"));
    await screen.findByText("bob");
    expect(calls.at(-1)?.url.searchParams.get("q")).toBe("小王");
    expect(calls.at(-1)?.url.searchParams.get("page")).toBe("1");
    expect(calls.every((c) => c.method === "GET" && c.url.pathname === "/api/admin/reservations/credit/accounts")).toBe(true);
  });

  it("shows grant batches, filters by Beijing dates and pages the selected user's records", async () => {
    const calls = stubFetch({
      "/api/admin/reservations/credit/accounts": directory,
      [audit]: (url: URL) => {
        const q = url.searchParams;
        if (q.get("view") === "entries") return { items: [{ entries: [
          { at: "2026-11-11T00:00:00Z", node: "gpu", bookingId: "order", reason: "book", deltaUnits: -384 },
          { at: "2026-11-11T00:01:00Z", node: "gpu", bookingId: "order", reason: "refund", deltaUnits: 32 },
        ] }] };
        if (!q.get("cursor")) return { items: [], next: "next1" };
        return { items: [{
          id: "b", bookingId: "order", phase: "Cancelled", purpose: "训练", resourceType: "gpu", node: "gpu",
          start: "2026-11-11T02:00:00Z", end: "2026-11-11T03:00:00Z", paidUnits: 352, channel: "priority",
        }] };
      },
    });
    renderWithProviders(<AdminCreditsPage />, { me: stubMe({ admin: true }), route: "/admin/credits?cluster=a" });
    fireEvent.click(await screen.findByRole("button", { name: "查看详情 bob" }));
    const details = within(screen.getByRole("dialog"));
    expect(details.getByText("2026-11-09 00:00")).toBeTruthy();
    expect(details.getByText("未记录")).toBeTruthy();
    fireEvent.click(details.getByText("历史预约"));
    fireEvent.click(await details.findByText("下一页"));
    await details.findByText("已取消");
    expect(details.getByText("用途 · 训练")).toBeTruthy();
    expect(calls.at(-1)?.url.searchParams.get("cursor")).toBe("next1");
    fireEvent.change(details.getByLabelText("起始日期"), { target: { value: "2026-11-11" } });
    fireEvent.change(details.getByLabelText("截止日期"), { target: { value: "2026-11-11" } });
    await waitFor(() => expect(calls.at(-1)?.url.searchParams.get("to")).toBe("2026-11-11T16:00:00.000Z"));
    const params = calls.at(-1)!.url.searchParams;
    expect(params.get("from")).toBe("2026-11-10T16:00:00.000Z");
    expect(params.get("cluster")).toBe("a");
    expect(params.has("cursor")).toBe(false);
    fireEvent.click(details.getByText("消费流水"));
    expect(await details.findByText("-0.75 Credit")).toBeTruthy();
    expect(details.getByText("+0.0625 Credit")).toBeTruthy();
    expect(calls.every((c) => c.method === "GET")).toBe(true);
  });
});
