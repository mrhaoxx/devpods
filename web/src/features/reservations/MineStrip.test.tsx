import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { screen, within } from "@testing-library/react";
import { MineStrip } from "./MineStrip";
import { renderWithProviders, stubFetch } from "../../test/render";

const res = (over: object) => ({ id: "r1", node: "m801", user: "alice", start: "2026-11-30T23:00:00Z", end: "2026-12-01T01:12:03Z", phase: "Active", mine: true, canManage: true, ...over });

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.setSystemTime(new Date("2026-12-01T00:00:00Z"));
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("MineStrip", () => {
  it("keeps current and upcoming reservations in separate caches per mode", async () => {
    stubFetch({
      "/api/reservations/next": (url: URL) => url.searchParams.get("mode") === "legacy"
        ? { current: res({ gpu: 4 }) }
        : { current: res({ node: "g100", resourceType: "gpu" }) },
    });
    renderWithProviders(<><MineStrip mode="legacy" /><MineStrip mode="credit" /></>);
    expect(await screen.findByText("m801 · 4 卡")).toBeTruthy();
    expect(await screen.findByText("g100 · GPU only")).toBeTruthy();
  });

  it("counts down the reservation one is in, and says what its end does", async () => {
    stubFetch({ "/api/reservations/next": { current: res({ gpu: 4, atEnd: ["alice-dev"] }) } });
    renderWithProviders(<MineStrip />);
    const s = await screen.findByRole("group", { name: "我的预约" });
    const cur = within(s).getByRole("group", { name: "正在用的预约" });
    expect(within(cur).getByRole("timer").textContent).toBe("1:12:03");
    expect(cur.textContent).toContain("m801 · 4 卡");
    expect(cur.textContent).toContain("结束后 alice-dev 会休眠");
    expect(within(s).getByRole("group", { name: "下一个预约" }).textContent).toContain("没有下一个预约");
  });

  it("counts down to the next one's start, with its machine and span, and what its start will clear", async () => {
    stubFetch({
      "/api/reservations/next": {
        next: res({ id: "r2", node: "m800", start: "2026-12-01T03:47:57Z", end: "2026-12-01T07:47:57Z", phase: "Upcoming", clears: [{ devpod: "", owner: "bob", at: "2026-12-01T03:47:57Z" }] }),
      },
    });
    renderWithProviders(<MineStrip />);
    const s = await screen.findByRole("group", { name: "我的预约" });
    const next = within(s).getByRole("group", { name: "下一个预约" });
    expect(within(next).getByRole("timer").textContent).toBe("3:47:57");
    expect(next.textContent).toContain("m800 · 整机");
    expect(within(s).queryByRole("group", { name: "开始时会清走" })).toBeNull();
    expect(within(s).getByRole("group", { name: "正在用的预约" }).textContent).toContain("现在没有预约");
  });

  it("with neither, three quiet cells; and nothing at all if it cannot be read", async () => {
    stubFetch({ "/api/reservations/next": {} });
    const first = renderWithProviders(<MineStrip />);
    const s = await screen.findByRole("group", { name: "我的预约" });
    expect(s.textContent).toContain("现在没有预约");
    expect(s.textContent).toContain("没有下一个预约");
    expect(within(s).queryByRole("timer")).toBeNull();
    first.unmount();
    stubFetch({});
    const none = renderWithProviders(<MineStrip />);
    await vi.waitFor(() => expect(none.container.textContent).toBe(""));
  });
});
