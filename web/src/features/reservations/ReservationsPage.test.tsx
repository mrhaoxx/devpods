import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Route, Routes } from "react-router-dom";
import { ReservationsPage } from "./ReservationsPage";
import { renderWithProviders, stubFetch, stubMe } from "../../test/render";

const now = "2026-11-12T02:10:00Z"; // 10:10:00 in Shanghai
const rules = { granularitySeconds: 600, maxDurationSeconds: 0, maxAdvanceSeconds: 1209600, clearNoticeSeconds: 1800, timezone: "Asia/Shanghai", now };
const node = (name: string, o: object = {}) => ({
  name, ready: true, cpu: { allocatable: 64, allocated: 8 }, mem: { allocatable: 1, allocated: 0 }, gpuModel: "A100", gpuTotal: 8, gpuUsed: 0,
  reservable: true, reservationRequired: true, access: "reservation", pending: 0, mine: null, selectable: false, ...o,
});
const block = (o: object) => ({ id: "r1", node: "g206", user: "alice", start: "2026-11-12T04:00:00Z", end: "2026-11-12T06:00:00Z", phase: "Upcoming", mine: true, ...o });
const me = () => stubMe({ features: { ...stubMe().features, reservations: true } });
type Dialog = ReturnType<typeof within>;
const input = (d: Dialog, label: string) => d.getByLabelText(label) as HTMLInputElement;

describe("ReservationsPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });
  const at = () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(now));
  };

  it("lists the reservable machines I may use, needing a reservation or not; overlapping ones share a row; the form reserves at once", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": {
        items: [
          node("g206"),
          node("g207", { reservationRequired: false, access: "ok", selectable: true }),
          node("g208", { reservationRequired: false, access: "denied" }),
          node("c101", { reservable: false }),
        ],
      },
      "/api/reservations": { items: [block({ id: "b1", user: "bob", mine: false }), block({ id: "b2", user: "carol", mine: false, start: "2026-11-12T04:30:00Z", end: "2026-11-12T05:30:00Z" })] },
      "POST /api/reservations": block({ id: "new" }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = await screen.findByRole("group", { name: "g206 的预约" });
    expect(screen.getByRole("group", { name: "g207 的预约" })).toBeTruthy(); // no reservation needed there: reservable all the same
    expect(screen.queryByRole("group", { name: "g208 的预约" })).toBeNull(); // barred
    expect(screen.queryByRole("group", { name: "c101 的预约" })).toBeNull(); // not reservable
    expect(await within(row).findByText(/bob · 12:00:00–14:00:00/)).toBeTruthy();
    expect(within(row).getByText(/carol · 12:30:00–13:30:00/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    // the system's own pickers; from the slot now is in (no gap before the reservation), an hour long
    expect(input(dialog, "开始").value).toBe("2026-11-12T10:10");
    expect(input(dialog, "结束").value).toBe("2026-11-12T11:10");
    // not on a ten-minute mark: rounded out, said, not refused
    fireEvent.change(input(dialog, "结束"), { target: { value: "2026-11-12T11:55" } }); // up to bob's (his holds the whole machine)
    expect(dialog.queryByRole("alert")).toBeNull();
    expect(dialog.getByText(/实际预约：11\/12 四 10:10:00 – 11\/12 四 12:00:00/)).toBeTruthy();
    fireEvent.click(dialog.getByRole("button", { name: "预约" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toBe('{"node":"g206","start":"2026-11-12T02:10:00.000Z","end":"2026-11-12T04:00:00.000Z"}'));
  });

  it("shows only current legacy clusters in the timeline, list and form, without credit controls", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": { ...rules, creditDefault: true },
      "/api/nodes": { items: [node("g206", { cluster: "a" }), node("g207", { cluster: "b" }), node("g208", { cluster: "c" })] },
      "/api/reservations": {
        credit: { a: false, b: true },
        items: [block({ cluster: "a", purpose: "regular" }), block({ id: "r2", node: "g207", cluster: "b", purpose: "hidden" })],
      },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    await screen.findByRole("group", { name: "g206 的预约" });
    expect(screen.queryByRole("group", { name: "g207 的预约" })).toBeNull();
    expect(screen.queryByRole("group", { name: "g208 的预约" })).toBeNull();
    const table = within(await screen.findByRole("table", { name: "我的预约" }));
    expect(table.getByText("regular")).toBeTruthy();
    expect(table.queryByText("hidden")).toBeNull();
    expect(screen.queryByText(/配额制|额度明细/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "预约节点" }));
    const d = within(screen.getByRole("dialog"));
    expect(d.getAllByRole("checkbox")).toHaveLength(1);
    expect(d.getByLabelText("a · g206")).toBeTruthy();
    expect(d.queryByText(/GPU only|CPU only/)).toBeNull();
    expect(calls.some((c) => c.url.pathname.endsWith("/credits") || c.url.pathname.endsWith("/quote"))).toBe(false);
  });

  it("treats an empty mode map as no legacy nodes, even on a single-cluster console", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [], credit: {} },
      "/api/reservations/next": {},
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    await screen.findByRole("group", { name: "我的预约" });
    expect(calls.some((c) => c.url.searchParams.get("mode") === "legacy")).toBe(true);
    expect(screen.queryByRole("group", { name: "g206 的预约" })).toBeNull();
    expect((screen.getByRole("button", { name: "预约节点" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("a machine read-only to me is a row of the timeline — its reservations shown — and not one I can reserve", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { access: "view", selectable: false, reason: "read-only" }), node("g207")] },
      "/api/reservations": { items: [block({ id: "b1", user: "bob", mine: false })] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = await screen.findByRole("group", { name: "g206 的预约" });
    expect(within(row).getByRole("button", { name: /bob/ })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "预约节点" }));
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.queryByText("g206")).toBeNull();
    expect(dialog.getAllByText(/g207/).length).toBeGreaterThan(0);
  });

  it("draws what a running queue job holds, until when at most; it opens the job", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": {
        items: [],
        jobs: [{ id: "abc12", owner: "bob", mine: false, rank: 0, node: "g206", gpu: 4, cpu: 48, start: "2026-11-12T01:00:00Z", end: "2026-11-12T13:00:00Z" }],
      },
    });
    renderWithProviders(
      <Routes>
        <Route path="/" element={<ReservationsPage />} />
        <Route path="/queue/:cluster/:id" element={<div>job page</div>} />
      </Routes>,
      { me: me() },
    );
    const row = await screen.findByRole("group", { name: "g206 的预约" });
    const hold = await within(row).findByRole("button", { name: "队列 abc12 · bob · 至 21:00:00" });
    expect(hold.getAttribute("title")).toMatch(/不可抢占：预约要给它留出空间/);
    fireEvent.click(hold);
    expect(await screen.findByText("job page")).toBeTruthy();
  });

  it("a drag across rows picks those machines and that time", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206"), node("g207"), node("g208")] },
      "/api/reservations": { items: [] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const tracks = await Promise.all(["g206", "g207", "g208"].map((n) => screen.findByRole("group", { name: `${n} 的预约` })));
    // the page is not laid out here: say where each row is — the track holds the whole bookable window (15 days here), 3 days a 1000 px as the 3-day zoom shows it
    tracks.forEach((t, i) => (t.getBoundingClientRect = () => ({ left: 0, width: 5000, top: i * 50, height: 50, right: 5000, bottom: (i + 1) * 50, x: 0, y: i * 50, toJSON: () => ({}) })));
    const elementFromPoint = (_x: number, y: number) => tracks[Math.min(2, Math.floor(y / 50))];
    if (!("PointerEvent" in window)) {
      // jsdom: pointer events as mouse events, so they carry their coordinates
      class PointerEvent extends MouseEvent {
        pointerId: number;
        constructor(type: string, init: PointerEventInit = {}) {
          super(type, init);
          this.pointerId = init.pointerId ?? 0;
        }
      }
      vi.stubGlobal("PointerEvent", PointerEvent);
    }
    Object.defineProperty(document, "elementFromPoint", { value: elementFromPoint, configurable: true });
    try {
      // 15 days from 11/12 00:00:00 Shanghai over 5000 px (3 days a 1000 px): 166.7 px ≈ 12:00:00, 194.4 px ≈ 13:59:00
      // a press there starts no text selection
      expect(fireEvent.pointerDown(tracks[0], { clientX: 166.7, clientY: 10, pointerId: 1, cancelable: true })).toBe(false);
      fireEvent.pointerMove(tracks[0], { clientX: 194.4, clientY: 120, pointerId: 1 });
      // while dragging: no text is selected, and the time is said once, on the top row
      expect(tracks[0].closest("[data-row]")!.parentElement!.className).toMatch(/select-none/);
      expect(screen.getAllByText(/12:00:00–14:00:00 ·/)).toHaveLength(1);
      fireEvent.pointerUp(tracks[0], { clientX: 194.4, clientY: 120, pointerId: 1 });
      const dialog = within(await screen.findByRole("dialog"));
      for (const n of ["g206", "g207", "g208"]) expect((dialog.getByLabelText(n) as HTMLInputElement).checked).toBe(true);
      expect(input(dialog, "开始").value).toBe("2026-11-12T12:00");
      expect(input(dialog, "结束").value).toBe("2026-11-12T14:00");
      expect(dialog.getByRole("button", { name: "预约 3 台" })).toBeTruthy();
    } finally {
      Reflect.deleteProperty(document, "elementFromPoint");
    }
  });

  it("a drag from the past into the future starts at the slot now is in; one wholly past cannot be reserved", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const track = await screen.findByRole("group", { name: "g206 的预约" });
    track.getBoundingClientRect = () => ({ left: 0, width: 5000, top: 0, height: 50, right: 5000, bottom: 50, x: 0, y: 0, toJSON: () => ({}) });
    if (!("PointerEvent" in window)) {
      class PointerEvent extends MouseEvent {
        pointerId: number;
        constructor(type: string, init: PointerEventInit = {}) {
          super(type, init);
          this.pointerId = init.pointerId ?? 0;
        }
      }
      vi.stubGlobal("PointerEvent", PointerEvent);
    }
    Object.defineProperty(document, "elementFromPoint", { value: () => track, configurable: true });
    try {
      // 15 days over 5000 px (3 days a 1000 px): 111.1 px ≈ 08:00:00, 125 px ≈ 09:00:00, 194.4 px ≈ 13:59:00; now is 10:1x
      fireEvent.pointerDown(track, { clientX: 111.2, clientY: 10, pointerId: 1, cancelable: true });
      fireEvent.pointerMove(track, { clientX: 125.1, clientY: 10, pointerId: 1 });
      expect(screen.getByText(/不可预约/)).toBeTruthy();
      fireEvent.pointerUp(track, { clientX: 125.1, clientY: 10, pointerId: 1 });
      expect(screen.queryByRole("dialog")).toBeNull();

      fireEvent.pointerDown(track, { clientX: 125.1, clientY: 10, pointerId: 1, cancelable: true });
      fireEvent.pointerMove(track, { clientX: 194.4, clientY: 10, pointerId: 1 });
      expect(screen.getByText(/10:10:00–14:00:00 ·/)).toBeTruthy();
      expect(screen.queryByText(/不可预约/)).toBeNull();
      fireEvent.pointerUp(track, { clientX: 194.4, clientY: 10, pointerId: 1 });
      const dialog = within(await screen.findByRole("dialog"));
      expect(input(dialog, "开始").value).toBe("2026-11-12T10:10");
      expect(input(dialog, "结束").value).toBe("2026-11-12T14:00");
    } finally {
      Reflect.deleteProperty(document, "elementFromPoint");
    }
  });

  it("reserves several machines at once; one refused is said and stays picked, the others are made", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206"), node("g207"), node("g208")] },
      "/api/reservations": { items: [] },
      "POST /api/reservations": (_u: URL, init?: RequestInit) =>
        String(init?.body).includes('"g207"')
          ? new Response(JSON.stringify({ code: "NOT_RESERVABLE", message: "g207 is not reservable" }), { status: 409 })
          : block({ id: "new" }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    expect((dialog.getByLabelText("g206") as HTMLInputElement).checked).toBe(true); // the one it was opened on
    fireEvent.click(dialog.getByLabelText("g207"));
    fireEvent.click(dialog.getByLabelText("g208"));
    fireEvent.click(dialog.getByRole("button", { name: "预约 3 台" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "POST")).toHaveLength(3));
    expect(calls.filter((c) => c.method === "POST").map((c) => JSON.parse(c.body!).node).sort()).toEqual(["g206", "g207", "g208"]);
    expect(await dialog.findByText(/g207：这台机器没有开放预约/)).toBeTruthy();
    expect(dialog.getByText(/2 台已预约/)).toBeTruthy();
    expect((dialog.getByLabelText("g207") as HTMLInputElement).checked).toBe(true);
    expect((dialog.getByLabelText("g206") as HTMLInputElement).checked).toBe(false);
  });

  it("my reservations come a page at a time: 加载更多 brings the earlier ones", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": (url: URL) =>
        url.searchParams.get("mine") !== "1"
          ? { items: [] } // the timeline's
          : url.searchParams.get("cursor") === "c1"
            ? { items: [block({ id: "older", start: "2026-10-01T01:00:00Z", end: "2026-10-01T02:00:00Z", phase: "Ended" })] }
            : { items: [block({ id: "newer" })], next: "c1" },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const table = within(await screen.findByRole("table", { name: "我的预约" }));
    await waitFor(() => expect(table.getAllByRole("row")).toHaveLength(2)); // the header and one
    fireEvent.click(screen.getByRole("button", { name: "加载更多" }));
    await waitFor(() => expect(table.getAllByRole("row")).toHaveLength(3));
    expect(table.getByText("已结束")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "加载更多" })).toBeNull(); // no page after
    const mine = calls.filter((c) => c.url.searchParams.get("mine") === "1");
    expect(mine[0].url.searchParams.get("limit")).toBe("50");
    expect(mine.map((c) => c.url.searchParams.get("mode"))).toEqual(["legacy", "legacy"]);
  });

  it("my reservations are cancelled together: picked, confirmed, each released or cancelled", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206"), node("g207")] },
      "/api/reservations": {
        items: [
          block({ id: "act", start: "2026-11-12T01:00:00Z", end: "2026-11-12T03:00:00Z", phase: "Active" }),
          block({ id: "up", node: "g207" }),
          block({ id: "old", start: "2026-11-11T01:00:00Z", end: "2026-11-11T02:00:00Z", phase: "Ended" }),
        ],
      },
      "DELETE /api/reservations/act": new Response(null, { status: 204 }),
      "DELETE /api/reservations/up": new Response(null, { status: 204 }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    // the list's own table: every row picked; an ended one is not cancelled
    const table = within(await screen.findByRole("table", { name: "我的预约" }));
    fireEvent.click(table.getByLabelText("全选"));
    fireEvent.click(screen.getByRole("button", { name: "取消所选（2）" }));
    const confirm = within(screen.getByRole("dialog"));
    expect(confirm.getByText(/1 份进行中的会提前释放/)).toBeTruthy();
    fireEvent.click(confirm.getByRole("button", { name: "取消 2 份预约" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "DELETE").map((c) => c.url.pathname).sort()).toEqual(["/api/reservations/act", "/api/reservations/up"]));
    expect(await screen.findByText(/取消预约：成功 2，失败 0/)).toBeTruthy();
  });

  it("my reservations: an active one has its end moved or is released, an upcoming one is cancelled", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "act", start: "2026-11-12T01:00:00Z", end: "2026-11-12T03:00:00Z", phase: "Active" }), block({ id: "up" })] },
      "PATCH /api/reservations/act": block({ id: "act" }),
      "DELETE /api/reservations/up": new Response(null, { status: 204 }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const menu = async (state: string) => {
      const row = (await screen.findByText(state)).closest("tr") as HTMLElement;
      fireEvent.keyDown(within(row).getByRole("button", { name: /操作$/ }), { key: "Enter" });
      return within(await screen.findByRole("menu"));
    };
    fireEvent.click((await menu("进行中")).getByRole("menuitem", { name: "修改" }));
    const dialog = within(screen.getByRole("dialog"));
    // it has started: its start stays; its end is what it is, moved by hand
    expect(input(dialog, "开始").disabled).toBe(true);
    expect(input(dialog, "结束").value).toBe("2026-11-12T11:00");
    fireEvent.change(input(dialog, "结束"), { target: { value: "2026-11-12T11:10" } });
    fireEvent.click(dialog.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe('{"end":"2026-11-12T03:10:00.000Z"}'));

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.click((await menu("即将开始")).getByRole("menuitem", { name: "取消" }));
    fireEvent.click(screen.getByRole("button", { name: "取消预约" }));
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url.pathname === "/api/reservations/up")).toBe(true));
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    expect((await menu("进行中")).getByRole("menuitem", { name: "提前释放" })).toBeTruthy();
  });

  it("anyone opens a reservation's details; another's I may not manage has no actions", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "b1", user: "bob", displayName: "小博", mine: false, canManage: false, purpose: "跑基准" }), block({})] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = await screen.findByRole("group", { name: "g206 的预约" });
    expect(await within(row).findByRole("button", { name: /alice · 12:00/ })).toBeTruthy();
    const other = await within(row).findByRole("button", { name: /小博 · 12:00/ });
    expect(other.title).toContain("小博（bob）");
    fireEvent.click(other);
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByText(/跑基准/)).toBeTruthy();
    expect(dialog.getByText("小博（bob）")).toBeTruthy();
    for (const name of [/修改/, /取消预约/, /提前释放/, /取消这个预约/]) expect(dialog.queryByRole("button", { name })).toBeNull();
  });

  it("a reservation's details say what it holds: some cards and cores, or the whole machine", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "b1", user: "bob", mine: false, gpu: 4, cpu: 96 }), block({ id: "b2", user: "carol", mine: false, start: "2026-11-12T08:00:00Z", end: "2026-11-12T09:00:00Z" })] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = await screen.findByRole("group", { name: "g206 的预约" });
    fireEvent.click((await within(row).findAllByRole("button", { name: /bob/ }))[0]);
    expect(within(await screen.findByRole("dialog")).getByText("4 卡 · 96 核")).toBeTruthy();
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "关闭" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.click((await within(row).findAllByRole("button", { name: /carol/ }))[0]);
    expect(within(await screen.findByRole("dialog")).getByText("整台")).toBeTruthy();
  });

  it("another's reservation I may manage (a grant) has 修改… and 取消预约", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "b2", user: "bob", mine: false, canManage: true })] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = await screen.findByRole("group", { name: "g206 的预约" });
    fireEvent.click(await within(row).findByRole("button", { name: /bob/ }));
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByRole("button", { name: "修改…" })).toBeTruthy();
    expect(dialog.getByRole("button", { name: "取消预约" })).toBeTruthy();
  });

  it("the purpose goes with the reservation; 为谁预约 only for one who may manage reservations", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [] },
      "POST /api/reservations": block({ id: "new" }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    expect(dialog.queryByLabelText("为谁预约")).toBeNull();
    fireEvent.change(dialog.getByLabelText("用途"), { target: { value: "跑基准" } });
    fireEvent.click(dialog.getByRole("button", { name: "预约" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "POST")!.body!).purpose).toBe("跑基准");
  });

  it("one granted 管理预约 may reserve for someone else", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { manageReservations: true })] },
      "/api/reservations": { items: [] },
      "POST /api/reservations": block({ id: "new", user: "bob", mine: false }),
    });
    const m = me();
    m.permissions = { setReservable: false, viewAudit: false, disconnectSessions: false, manageReservations: true };
    renderWithProviders(<ReservationsPage />, { me: m });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.change(dialog.getByLabelText("为谁预约"), { target: { value: "bob" } });
    fireEvent.click(dialog.getByRole("button", { name: "预约" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "POST")!.body!).user).toBe("bob");
  });

  it("我的预约 shows each one's purpose", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "m1", purpose: "训练 7B" })] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const table = await screen.findByRole("table");
    expect(await within(table).findByText("训练 7B")).toBeTruthy();
  });

  // the page is not laid out in jsdom: these say the sizes a browser would
  const pointerEvents = () => {
    if (!("PointerEvent" in window)) {
      class PointerEvent extends MouseEvent {
        pointerId: number;
        pointerType: string;
        constructor(type: string, init: PointerEventInit = {}) {
          super(type, init);
          this.pointerId = init.pointerId ?? 0;
          this.pointerType = init.pointerType ?? "mouse";
        }
      }
      vi.stubGlobal("PointerEvent", PointerEvent);
    }
  };

  it("zoom: 3 days of a 15-day window make the track 5 screens wide, 14 days about one", async () => {
    at();
    stubFetch({ "/api/reservations/rules": rules, "/api/nodes": { items: [node("g206")] }, "/api/reservations": { items: [] } });
    const was = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get(this: HTMLElement) {
        return this.hasAttribute("data-timeline") ? 600 : 0;
      },
    });
    try {
      renderWithProviders(<ReservationsPage />, { me: me() });
      const track = await screen.findByRole("group", { name: "g206 的预约" });
      await waitFor(() => expect(track.style.width).toBe("3000px"));
      fireEvent.click(screen.getByRole("radio", { name: "14 天" }));
      await waitFor(() => expect(track.style.width).toBe("643px"));
    } finally {
      if (was) Object.defineProperty(HTMLElement.prototype, "clientWidth", was);
    }
  });

  it("touch: a drag never selects (it scrolls); a tap opens the form at that machine and slot", async () => {
    at();
    stubFetch({ "/api/reservations/rules": rules, "/api/nodes": { items: [node("g206"), node("g207")] }, "/api/reservations": { items: [] } });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const tracks = await Promise.all(["g206", "g207"].map((n) => screen.findByRole("group", { name: `${n} 的预约` })));
    tracks.forEach((t, i) => (t.getBoundingClientRect = () => ({ left: 0, width: 5000, top: i * 50, height: 50, right: 5000, bottom: (i + 1) * 50, x: 0, y: i * 50, toJSON: () => ({}) })));
    pointerEvents();
    Object.defineProperty(document, "elementFromPoint", { value: (_x: number, y: number) => tracks[Math.min(1, Math.floor(y / 50))], configurable: true });
    try {
      // a swipe: the browser scrolls; no selection, no form
      fireEvent.pointerDown(tracks[1], { clientX: 166.7, clientY: 60, pointerId: 2, pointerType: "touch" });
      fireEvent.pointerMove(tracks[1], { clientX: 400, clientY: 62, pointerId: 2, pointerType: "touch" });
      expect(screen.queryAllByText(/12:00:00–/)).toHaveLength(0);
      fireEvent.pointerUp(tracks[1], { clientX: 400, clientY: 62, pointerId: 2, pointerType: "touch" });
      expect(screen.queryByRole("dialog")).toBeNull();
      // a tap: the form, for g207, from the tapped slot
      fireEvent.pointerDown(tracks[1], { clientX: 166.7, clientY: 60, pointerId: 3, pointerType: "touch" });
      fireEvent.pointerUp(tracks[1], { clientX: 168, clientY: 61, pointerId: 3, pointerType: "touch" });
      const dialog = within(await screen.findByRole("dialog"));
      expect((dialog.getByLabelText("g207") as HTMLInputElement).checked).toBe(true);
      expect((dialog.getByLabelText("g206") as HTMLInputElement).checked).toBe(false);
      expect(input(dialog, "开始").value).toBe("2026-11-12T12:00");
    } finally {
      Reflect.deleteProperty(document, "elementFromPoint");
    }
  });

  it("a purpose-only change to one under way sends the purpose alone (its end stays)", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "act", start: "2026-11-12T01:00:00Z", end: "2026-11-12T03:00:00Z", phase: "Active", canManage: true, purpose: "旧" })] },
      "PATCH /api/reservations/act": block({ id: "act" }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = (await screen.findByText("进行中")).closest("tr") as HTMLElement;
    fireEvent.keyDown(within(row).getByRole("button", { name: /操作$/ }), { key: "Enter" });
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "修改" }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.change(dialog.getByLabelText("用途"), { target: { value: "新" } });
    fireEvent.click(dialog.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe('{"purpose":"新"}'));
  });

  it("the timeline's reservations are fetched for the whole window it shows", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": { ...rules, maxAdvanceSeconds: 20 * 86400 },
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    await screen.findByRole("group", { name: "g206 的预约" });
    // 11/12 00:00:00 Shanghai + 21 days (now 10:10:00 + 20 days reaches into the 21st)
    await waitFor(() =>
      expect(calls.some((c) => c.url.pathname === "/api/reservations" && !c.url.searchParams.get("mine") && c.url.searchParams.get("to") === "2026-12-02T16:00:00.000Z")).toBe(true),
    );
  });

  it("a pen is like a finger: a drag never selects, a tap opens the form there", async () => {
    at();
    stubFetch({ "/api/reservations/rules": rules, "/api/nodes": { items: [node("g206")] }, "/api/reservations": { items: [] } });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const track = await screen.findByRole("group", { name: "g206 的预约" });
    track.getBoundingClientRect = () => ({ left: 0, width: 5000, top: 0, height: 50, right: 5000, bottom: 50, x: 0, y: 0, toJSON: () => ({}) });
    pointerEvents();
    Object.defineProperty(document, "elementFromPoint", { value: () => track, configurable: true });
    try {
      fireEvent.pointerDown(track, { clientX: 166.7, clientY: 10, pointerId: 4, pointerType: "pen" });
      fireEvent.pointerMove(track, { clientX: 300, clientY: 10, pointerId: 4, pointerType: "pen" });
      fireEvent.pointerUp(track, { clientX: 300, clientY: 10, pointerId: 4, pointerType: "pen" });
      expect(screen.queryByRole("dialog")).toBeNull();
      fireEvent.pointerDown(track, { clientX: 166.7, clientY: 10, pointerId: 5, pointerType: "pen" });
      fireEvent.pointerUp(track, { clientX: 167, clientY: 10, pointerId: 5, pointerType: "pen" });
      expect(input(within(await screen.findByRole("dialog")), "开始").value).toBe("2026-11-12T12:00");
    } finally {
      Reflect.deleteProperty(document, "elementFromPoint");
    }
  });

  it("each machine is a GPU band and a CPU band: a reservation is in both, as tall as its share; hovering one lights both", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } })] },
      "/api/reservations": { items: [block({ id: "b1", user: "bob", mine: false, start: "2026-11-12T02:00:00Z", end: "2026-11-12T03:00:00Z", gpu: 4, cpu: 96 })] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const track = await screen.findByRole("group", { name: "g206 的预约" });
    await within(track).findByRole("button", { name: /bob/ });
    const row = track.parentElement as HTMLElement;
    const g = track.querySelector('[data-band="gpu"] [data-res="b1"]') as HTMLElement;
    const c = track.querySelector('[data-band="cpu"] [data-res="b1"]') as HTMLElement;
    const band = track.querySelector('[data-band="gpu"]') as HTMLElement;
    expect(parseFloat(g.style.height)).toBeCloseTo(parseFloat(band.style.height) / 2, 1);
    expect(within(row).getByText("GPU 4/8")).toBeTruthy(); // now (10:10:00) is in it
    expect(within(row).getByText("CPU 96/192")).toBeTruthy();
    fireEvent.mouseEnter(g);
    expect(g.dataset.hot).toBe("true");
    expect(c.dataset.hot).toBe("true");
    fireEvent.mouseLeave(g);
    expect(g.dataset.hot).toBeUndefined();
  });

  it("a whole-machine reservation fills both bands; a CPU machine has only the CPU band; one over the machine is marked", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206"), node("c101", { gpuTotal: 0, gpuModel: undefined })] },
      "/api/reservations": {
        items: [block({ id: "w", user: "bob", mine: false, overbooked: true }), block({ id: "c", node: "c101", user: "carol", mine: false, gpu: 0, cpu: 16 })],
      },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const g206 = await screen.findByRole("group", { name: "g206 的预约" });
    await within(g206).findByRole("button", { name: /bob/ });
    for (const band of ["gpu", "cpu"]) {
      const el = g206.querySelector(`[data-band="${band}"]`) as HTMLElement;
      const b = el.querySelector('[data-res="w"]') as HTMLElement;
      expect(parseFloat(b.style.height)).toBeCloseTo(parseFloat(el.style.height), 1);
      expect(b.className).toMatch(/border-fail/);
      expect(b.className).not.toMatch(/border-line-strong/); // another's border would win over it
    }
    const c101 = screen.getByRole("group", { name: "c101 的预约" });
    expect(c101.querySelector('[data-band="gpu"]')).toBeNull();
    expect(within(c101).getByRole("button", { name: /carol/ })).toBeTruthy();
    expect(within(c101.parentElement as HTMLElement).queryByText(/^GPU/)).toBeNull();
  });

  it("reservations that overlap are both drawn, the later above the other: the band grows, a line where the machine ends", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": {
        items: [
          block({ id: "w1", user: "bob", mine: false, start: "2026-11-12T02:00:00Z", end: "2026-11-12T04:00:00Z" }),
          block({ id: "w2", user: "carol", mine: false, start: "2026-11-12T03:00:00Z", end: "2026-11-12T05:00:00Z" }),
        ],
      },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const g206 = await screen.findByRole("group", { name: "g206 的预约" });
    await within(g206).findByRole("button", { name: /carol/ });
    const band = g206.querySelector('[data-band="gpu"]') as HTMLElement;
    const w1 = band.querySelector('[data-res="w1"]') as HTMLElement;
    const w2 = band.querySelector('[data-res="w2"]') as HTMLElement;
    const px = (el: HTMLElement, k: "bottom" | "height") => parseFloat(el.style[k]);
    expect(px(w1, "bottom")).toBe(0);
    expect(px(w2, "bottom")).toBeGreaterThanOrEqual(px(w1, "bottom") + px(w1, "height")); // not on top of it
    expect(px(w1, "height") + px(w2, "height")).toBeCloseTo(px(band, "height"), 1); // the band holds both
    expect(w2.className).toMatch(/border-fail/); // past what the machine has — only that border: another's would hide it
    expect(w2.className).not.toMatch(/border-line-strong/);
    const line = band.querySelector("[data-cap]") as HTMLElement;
    expect(line).toBeTruthy();
    expect(px(line, "bottom")).toBeCloseTo(px(band, "height") / 2, 1); // where the machine's 8 cards end
  });

  it("a machine whose capacity is not known draws without NaN", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("z1", { gpuTotal: 0, gpuModel: undefined, cpu: { allocatable: 0, allocated: 0 } })] },
      "/api/reservations": { items: [block({ id: "w", node: "z1", user: "bob", mine: false }), block({ id: "p", node: "z1", user: "carol", mine: false, gpu: 0, cpu: 16, start: "2026-11-12T06:00:00Z", end: "2026-11-12T07:00:00Z" })] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const z1 = await screen.findByRole("group", { name: "z1 的预约" });
    await within(z1).findByRole("button", { name: /bob/ });
    expect((z1.parentElement as HTMLElement).innerHTML).not.toMatch(/NaN|Infinity/);
  });

  it("part of a machine: 4 卡 takes its share of the cores, and that is what is sent", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } })] },
      "/api/reservations": { items: [] },
      "POST /api/reservations": block({ id: "new", gpu: 4, cpu: 96 }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    const amounts = within(dialog.getByRole("radiogroup", { name: "要多少" }));
    expect(amounts.getAllByRole("radio").map((r) => r.textContent)).toEqual(["整台", "4 卡", "2 卡", "1 卡"]);
    expect(amounts.getByRole("radio", { name: "整台" }).getAttribute("aria-checked")).toBe("true"); // the time is free
    expect(dialog.getByText(/这段时间 g206 还能约 8 卡 · 192 核/)).toBeTruthy();
    fireEvent.click(amounts.getByRole("radio", { name: "4 卡" }));
    expect(dialog.getByText("→ 96 核")).toBeTruthy();
    fireEvent.click(dialog.getByRole("button", { name: "预约" }));
    // the cards: the console gives each machine its share of the cores
    await waitFor(() => expect(JSON.parse(calls.find((c) => c.method === "POST")?.body ?? "{}")).toMatchObject({ node: "g206", gpu: 4 }));
    expect(JSON.parse(calls.find((c) => c.method === "POST")!.body!)).not.toHaveProperty("cpu");
  });

  it("several machines: each gets its own share of the cores, and is judged by it", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } }), node("g207", { cpu: { allocatable: 64, allocated: 0 } })] },
      // 40 of g207's 64 cores are reserved: 4 cards' share there (32) does not fit
      "/api/reservations": { items: [block({ id: "c", node: "g207", user: "bob", mine: false, start: "2026-11-12T02:00:00Z", end: "2026-11-12T04:00:00Z", gpu: 0, cpu: 40 })] },
      "POST /api/reservations": block({ id: "new" }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.click(dialog.getByLabelText("g207"));
    fireEvent.click(within(dialog.getByRole("radiogroup", { name: "要多少" })).getByRole("radio", { name: "2 卡" }));
    expect(dialog.getByText(/✓ 这段时间 g206/)).toBeTruthy();
    expect(dialog.getByText(/✓ 这段时间 g207/)).toBeTruthy(); // 2 cards there take 16 cores: 24 are free
    fireEvent.click(within(dialog.getByRole("radiogroup", { name: "要多少" })).getByRole("radio", { name: "4 卡" }));
    expect(dialog.getByText(/⚠ g207 这段时间已有预约，会与之重叠：届时与对方共用这台机器（不重叠最多还能约 8 卡 · 24 核）/)).toBeTruthy();
    fireEvent.click(within(dialog.getByRole("radiogroup", { name: "要多少" })).getByRole("radio", { name: "2 卡" }));
    fireEvent.click(dialog.getByRole("button", { name: "预约 2 台" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "POST")).toHaveLength(2));
    for (const c of calls.filter((c) => c.method === "POST")) expect(JSON.parse(c.body!)).not.toHaveProperty("cpu");
  });

  it("picking a machine of another size starts the amount over", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206"), node("c101", { gpuTotal: 0, gpuModel: undefined })] },
      "/api/reservations": { items: [] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.click(within(dialog.getByRole("radiogroup", { name: "要多少" })).getByRole("radio", { name: "4 卡" }));
    fireEvent.click(dialog.getByLabelText("g206"));
    fireEvent.click(dialog.getByLabelText("c101"));
    const amounts = within(dialog.getByRole("radiogroup", { name: "要多少" }));
    expect(amounts.getAllByRole("radio").map((r) => r.textContent)).toEqual(["整台", "32 核", "16 核"]);
    expect(amounts.getByRole("radio", { name: "整台" }).getAttribute("aria-checked")).toBe("true");
  });

  it("over a time already reserved it says the reservations will overlap, and may be sent all the same", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "w", user: "bob", mine: false, start: "2026-11-12T02:00:00Z", end: "2026-11-12T04:00:00Z" })] },
      "POST /api/reservations": { id: "n", node: "g206", user: "alice", start: "2026-11-12T02:10:00Z", end: "2026-11-12T03:00:00Z", phase: "Active", mine: true, overbooked: true },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    // said, as a notice — not as a refusal
    expect(dialog.getByText(/g206 这段时间已有预约，会与之重叠：届时与对方共用这台机器/)).toBeTruthy();
    expect(dialog.queryByText(/已约满/)).toBeNull();
    const send = dialog.getByRole("button", { name: "预约" }) as HTMLButtonElement;
    expect(send.disabled).toBe(false);
    fireEvent.click(send);
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toContain('"node":"g206"'));
  });

  it("a start within the notice says others are told first", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    expect(dialog.getByText(/最晚 10:40:00 前腾出/)).toBeTruthy(); // from now: the notice is 30 minutes
  });

  it("an edit sends a new amount only when it changed", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } })] },
      "/api/reservations": { items: [block({ id: "up", gpu: 4, cpu: 96, canManage: true })] },
      "PATCH /api/reservations/up": block({ id: "up", gpu: 2, cpu: 48 }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = (await screen.findByText("即将开始")).closest("tr") as HTMLElement;
    fireEvent.keyDown(within(row).getByRole("button", { name: /操作$/ }), { key: "Enter" });
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "修改" }));
    const dialog = within(screen.getByRole("dialog"));
    const amounts = within(dialog.getByRole("radiogroup", { name: "要多少" }));
    expect(amounts.getByRole("radio", { name: "4 卡" }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(amounts.getByRole("radio", { name: "2 卡" }));
    fireEvent.click(dialog.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe('{"gpu":2,"cpu":48}'));
  });

  it("one that overlaps another can have its purpose changed, be shortened, or be lengthened over the other (said, not refused)", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": {
        items: [
          block({ id: "a", start: "2026-11-12T02:00:00Z", end: "2026-11-12T03:00:00Z", phase: "Active", canManage: true, overbooked: true }),
          block({ id: "b", user: "bob", mine: false, start: "2026-11-12T02:30:00Z", end: "2026-11-12T04:00:00Z", overbooked: true }),
        ],
      },
      "PATCH /api/reservations/a": block({ id: "a" }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const row = (await screen.findByText("进行中")).closest("tr") as HTMLElement;
    fireEvent.keyDown(within(row).getByRole("button", { name: /操作$/ }), { key: "Enter" });
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "修改" }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.change(input(dialog, "结束"), { target: { value: "2026-11-12T11:30" } }); // past its end, over bob's
    expect((dialog.getByRole("button", { name: "保存" }) as HTMLButtonElement).disabled).toBe(false);
    expect(dialog.getByText(/g206 这段时间已有预约，会与之重叠/)).toBeTruthy();
    fireEvent.change(input(dialog, "结束"), { target: { value: "2026-11-12T10:40" } }); // shorter
    fireEvent.change(dialog.getByLabelText("用途"), { target: { value: "新" } });
    const save = dialog.getByRole("button", { name: "保存" }) as HTMLButtonElement;
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe('{"end":"2026-11-12T02:40:00.000Z","purpose":"新"}'));
  });

  it("a short reservation is still wide enough to tap", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [block({ id: "s1", user: "bob", mine: false, start: "2026-11-12T04:00:00Z", end: "2026-11-12T04:10:00Z" })] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const b = await within(await screen.findByRole("group", { name: "g206 的预约" })).findByRole("button", { name: /bob/ });
    expect(b.style.minWidth).toBe("16px");
  });
  it("where reservations are of whole machines: the form asks no amount and sends none; a machine is one band", async () => {
    at();
    const calls = stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } })] },
      "/api/reservations": { items: [block({ id: "b1", start: "2026-11-12T06:00:00Z", end: "2026-11-12T08:00:00Z" })], partial: { "": false } },
      "POST /api/reservations": block({ id: "new" }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const track = (await screen.findAllByText("g206"))[0].closest("[data-row]") as HTMLElement;
    await waitFor(() => expect(track.querySelectorAll("[data-band]").length).toBe(1));
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    expect(dialog.queryByRole("radiogroup", { name: "要多少" })).toBeNull();
    expect(dialog.queryByLabelText("CPU 核数")).toBeNull();
    fireEvent.click(dialog.getByRole("button", { name: "预约" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    const sent = JSON.parse(calls.find((c) => c.method === "POST")!.body!);
    expect(sent).not.toHaveProperty("gpu");
    expect(sent).not.toHaveProperty("cpu");
  });
  it("several clusters: amounts are asked only while every machine picked is of a cluster that allows parts", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g1", { cluster: "a" }), node("g2", { cluster: "b" })] },
      "/api/reservations": { items: [], partial: { a: false, b: true } },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    const box = (name: RegExp) => dialog.getByRole("checkbox", { name }) as HTMLInputElement;
    expect(box(/g1/).checked).toBe(true);
    expect(dialog.queryByRole("radiogroup", { name: "要多少" })).toBeNull();
    fireEvent.click(box(/g1/));
    fireEvent.click(box(/g2/));
    expect(await dialog.findByRole("radiogroup", { name: "要多少" })).toBeTruthy();
    fireEvent.click(box(/g1/));
    await waitFor(() => expect(dialog.queryByRole("radiogroup", { name: "要多少" })).toBeNull());
  });

  it("whole machines: a queue job of cores and no cards on a machine of cards is still drawn (its CPU band shows)", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206")] },
      "/api/reservations": { items: [], partial: { "": false }, jobs: [{ id: "cpu01", rank: 0, owner: "bob", node: "g206", gpu: 0, cpu: 8, start: "2026-11-12T02:00:00Z", end: "2026-11-12T05:00:00Z", mine: false, preemptible: false }] },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const track = (await screen.findAllByText("g206"))[0].closest("[data-row]") as HTMLElement;
    // once the timeline is read (whole machines): the job is drawn, in its CPU band
    await waitFor(() => expect(track.querySelector('[data-res="job-cpu01-0"]')).not.toBeNull());
    expect(track.querySelector('[data-band="cpu"] [data-res="job-cpu01-0"]')).not.toBeNull();
  });

  it("whole machines: the form says whether the machine is free then, not how many cards; editing one of part left from before says what it holds", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } })] },
      "/api/reservations": { items: [block({ id: "p1", gpu: 2, cpu: 48, start: "2026-11-12T06:00:00Z", end: "2026-11-12T08:00:00Z" })], partial: { "": false } },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    let dialog = within(screen.getByRole("dialog"));
    expect(await dialog.findByText(/这段时间 g206 空着/)).toBeTruthy();
    expect(dialog.queryByText(/还能约/)).toBeNull();
    expect(dialog.getByText(/预约期间整台机器只归你/)).toBeTruthy();
    fireEvent.click(dialog.getByRole("button", { name: "取消" }));
    // my partial one, from when parts were allowed: its change says what it holds
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const track = screen.getAllByText("g206")[0].closest("[data-row]") as HTMLElement;
    fireEvent.click(track.querySelector('[data-res="p1"]') as HTMLElement);
    fireEvent.click(await screen.findByRole("button", { name: "修改…" }));
    dialog = within(await screen.findByRole("dialog"));
    expect(await dialog.findByText(/这份预约：2 卡 · 48 核/)).toBeTruthy();
  });
  it("a refusal for asking part of a machine where whole ones are reserved is said in words (the switch turned off meanwhile)", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } })] },
      "/api/reservations": { items: [] },
      "POST /api/reservations": new Response(JSON.stringify({ code: "WHOLE_MACHINES", message: "reservations here are of whole machines: an admin may allow it" }), { status: 400 }),
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    fireEvent.click(await screen.findByRole("button", { name: "预约节点" }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.click(within(dialog.getByRole("radiogroup", { name: "要多少" })).getByRole("radio", { name: "4 卡" }));
    fireEvent.click(dialog.getByRole("button", { name: "预约" }));
    expect(await dialog.findByText(/这个集群只能预约整台机器/)).toBeTruthy();
    expect(dialog.queryByText(/reservations here are of whole machines/)).toBeNull();
  });

  it("whole machines: a reservation of part that ended before the window does not bring back the two bands", async () => {
    at();
    stubFetch({
      "/api/reservations/rules": rules,
      "/api/nodes": { items: [node("g206", { cpu: { allocatable: 192, allocated: 0 } })] },
      "/api/reservations": { items: [block({ id: "old", gpu: 2, cpu: 48, phase: "Ended", start: "2026-11-01T04:00:00Z", end: "2026-11-01T06:00:00Z" })], partial: { "": false } },
    });
    renderWithProviders(<ReservationsPage />, { me: me() });
    const track = (await screen.findAllByText("g206"))[0].closest("[data-row]") as HTMLElement;
    // the timeline is read (the kept reservation is of before its window): one band then, and still
    await waitFor(() => expect(track.querySelectorAll("[data-band]").length).toBe(1));
    await new Promise((r) => setTimeout(r, 200));
    expect(track.querySelectorAll("[data-band]").length).toBe(1);
  });
});
