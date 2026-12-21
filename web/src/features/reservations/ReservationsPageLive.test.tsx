import { afterEach, describe, expect, it, vi } from "vitest";
import { act, render, screen } from "@testing-library/react";
import { NowLine, ReservationsPage } from "./ReservationsPage";
import { fakeSocket, lastWS } from "../../test/fakeWS";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";

const now = "2026-11-12T02:10:00Z"; // 10:10 in Shanghai
const rules = { granularitySeconds: 600, maxDurationSeconds: 0, maxAdvanceSeconds: 1209600, clearNoticeSeconds: 1800, timezone: "Asia/Shanghai", now };
const node = (name: string) => ({
  name, ready: true, cpu: { allocatable: 64, allocated: 8 }, mem: { allocatable: 1, allocated: 0 }, gpuModel: "A100", gpuTotal: 8, gpuUsed: 0,
  reservable: true, reservationRequired: true, access: "reservation", pending: 0, mine: null, selectable: false,
});
const block = (o: object) => ({ id: "r1", node: "g206", user: "alice", start: "2026-11-12T04:00:00Z", end: "2026-11-12T06:00:00Z", phase: "Upcoming", mine: true, ...o });
const me = () => stubMe({ features: { ...stubMe().features, reservations: true } });
const stubs = () =>
  stubFetch({
    "/api/reservations/rules": rules,
    "/api/nodes": { items: [node("g206")] },
    "/api/reservations": { items: [block({})] },
    "/api/reservations/next": { next: block({}) },
  });

describe("ReservationsPage, live", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("the timeline's window and the viewer's strip are topics; a pushed reservation is drawn, and one's own list asked for again", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(now));
    const calls = stubs();
    renderWithProviders(<ReservationsPage />, { me: me(), socket: fakeSocket() });
    await screen.findByRole("group", { name: "g206 的预约" });
    expect(await screen.findByRole("group", { name: "我的预约" })).toBeTruthy(); // the strip
    act(() => lastWS().open());
    const win = lastWS().subs().find((m) => m.topic === "reservations")!;
    const asked = calls.find((c) => c.url.pathname === "/api/reservations" && c.url.searchParams.get("from"))!;
    expect(asked.url.searchParams.get("mode")).toBe("legacy");
    expect(win.params).toEqual({ from: asked.url.searchParams.get("from"), to: asked.url.searchParams.get("to"), mode: "legacy" });
    expect(calls.find((c) => c.url.pathname === "/api/reservations/next")?.url.searchParams.get("mode")).toBe("legacy");
    expect(lastWS().subs().find((m) => m.topic === "reservations.mine")?.params).toEqual({ mode: "legacy" });
    const mineAsked = () => calls.filter((c) => c.url.pathname === "/api/reservations" && c.url.searchParams.get("mine")).length;
    const before = mineAsked();
    act(() => lastWS().answer("reservations", { items: [block({}), block({ id: "r9", start: "2026-11-12T08:00:00Z", end: "2026-11-12T09:00:00Z" })] }));
    await vi.waitFor(() => expect(document.querySelectorAll('[data-res="r9"]').length).toBeGreaterThan(0));
    expect(screen.queryByRole("status")).toBeNull();
    await vi.waitFor(() => expect(mineAsked()).toBeGreaterThan(before)); // one of the viewer's changed
  });

  it("without the socket has no mark, and the strip all the same", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(now));
    stubs();
    renderWithProviders(<ReservationsPage />, { me: me() });
    await screen.findByRole("group", { name: "我的预约" });
    expect(screen.queryByRole("status")).toBeNull();
  });
});

describe("NowLine", () => {
  afterEach(() => vi.useRealTimers());

  it("is where now is in the window, moves each second, and dims what is past", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-01T06:00:00Z"));
    const from = Date.parse("2026-12-01T00:00:00Z");
    const to = Date.parse("2026-12-02T00:00:00Z");
    render(<NowLine from={from} to={to} skew={0} />);
    const line = screen.getByTestId("now-line");
    const past = screen.getByTestId("past");
    expect(line.style.left).toBe("25%");
    expect(past.style.width).toBe("25%");
    act(() => void vi.advanceTimersByTime(6 * 3600_000));
    expect(line.style.left).toBe("50%");
    expect(past.style.width).toBe("50%");
    // by the console's clock, where that differs
    render(<NowLine from={from} to={to} skew={6 * 3600_000} />);
    expect(screen.getAllByTestId("now-line")[1].style.left).toBe("75%");
  });

  it("outside the window draws no line; all of a window gone by is past", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-03T00:00:00Z"));
    render(<NowLine from={Date.parse("2026-12-01T00:00:00Z")} to={Date.parse("2026-12-02T00:00:00Z")} skew={0} />);
    expect(screen.queryByTestId("now-line")).toBeNull();
    expect(screen.getByTestId("past").style.width).toBe("100%");
  });
});
