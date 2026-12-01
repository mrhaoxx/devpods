import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { LogViewer } from "./LogViewer";
import { useTopic } from "../../data/ws/hooks";
import { fakeSocket, lastWS } from "../../test/fakeWS";
import { renderWithProviders, stubFetch } from "../../test/render";
import type { Job } from "../../data/api";

// a stand-in for the browser's EventSource: the test says what comes
class FakeES {
  static all: FakeES[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((m: { data: string }) => void) | null = null;
  private on: Record<string, ((m: { data: string }) => void)[]> = {};
  closed = false;
  constructor(public url: string) {
    FakeES.all.push(this);
    setTimeout(() => this.onopen?.(), 0);
  }
  addEventListener(kind: string, fn: (m: { data: string }) => void) {
    (this.on[kind] ??= []).push(fn);
  }
  onerror: (() => void) | null = null;
  close() {
    this.closed = true;
  }
  /** the stream ended, or the connection dropped */
  fail() {
    this.onerror?.();
  }
  say(kind: string, data: string) {
    if (kind === "line") this.onmessage?.({ data });
    else for (const fn of this.on[kind] ?? []) fn({ data });
  }
}

// as on a job's page: the page's own topic is what has the socket open
function OnJobPage({ children }: { children: React.ReactNode }) {
  useTopic({ topic: "job", params: { id: "abc12" }, queryKey: ["job", "abc12"] });
  return <>{children}</>;
}

const job = (extra: Partial<Job> = {}): Job => ({
  id: "abc12", owner: "u", phase: "Succeeded", nodes: 2, gpus: 1, cpus: 4, timeLimitSeconds: 3600, priority: 0, mine: true, canManage: true, submitted: "2026-11-27T00:00:00Z", attempts: 1,
  ranks: [{ rank: 0, node: "g1", phase: "Succeeded" }, { rank: 1, node: "g2", phase: "Succeeded" }],
  ...extra,
});
const piece = (text: string, start: number, size: number) =>
  new Response(text, { status: 200, headers: { "Content-Type": "text/plain", "X-Log-Size": String(size), "X-Log-Start": String(start), "X-Log-End": String(start + text.length) } });
const log = () => screen.getByRole("log", { name: "输出" });

describe("LogViewer", () => {
  beforeEach(() => {
    FakeES.all = [];
    vi.stubGlobal("EventSource", FakeES);
  });
  afterEach(() => vi.unstubAllGlobals());

  it("a kept log opens at its end and loads the piece before when its top comes in sight", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12/logs": (u: URL) => (u.searchParams.has("before") ? piece("early one\nearly two\n", 0, 5000) : piece("late \x1b[31mred\x1b[0m\nlast line\n", 4000, 5000)),
    });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    expect(await screen.findByText("last line")).toBeTruthy();
    const first = calls.find((c) => c.url.pathname === "/api/jobs/abc12/logs")!;
    expect(first.url.searchParams.get("tail")).toBe(String(256 << 10));
    expect(first.url.searchParams.get("rank")).toBe("0");
    expect(screen.getByText("red").style.color).toBe("var(--term-1)"); // coloured as the theme says, the code not shown
    expect(screen.getByRole("button", { name: /加载更早的输出/ })).toBeTruthy();
    expect(screen.queryByText("early one")).toBeNull();
    fireEvent.scroll(log(), { target: { scrollTop: 0 } });
    expect(await screen.findByText("early one")).toBeTruthy();
    expect(calls.some((c) => c.url.searchParams.get("before") === "4000")).toBe(true);
    expect(screen.queryByRole("button", { name: /加载更早的输出/ })).toBeNull(); // its start is loaded
    expect(screen.getByRole("link", { name: "下载" }).getAttribute("href")).toBe("/api/jobs/abc12/logs?rank=0");
  });

  it("a running rank is followed from its last lines; a line drawn again stays one line", async () => {
    stubFetch({});
    const running = job({ phase: "Running", ranks: [{ rank: 0, node: "g1", phase: "Running" }] });
    renderWithProviders(<LogViewer job={running} rank={0} attempt={1} />);
    await waitFor(() => expect(FakeES.all.length).toBe(1));
    const es = FakeES.all[0];
    expect(es.url).toBe("/api/jobs/abc12/logs?rank=0&follow=1&cr=1&tailLines=5000");
    act(() => {
      es.say("line", "epoch 1");
      es.say("cr", "");
      es.say("part", " 10%|#");
      es.say("cr", " 10%|#");
      es.say("part", " 90%|#########");
    });
    // the bar's two states are one line, the last one
    await waitFor(() => expect(Array.from(log().querySelectorAll("[data-line]")).map((r) => r.textContent)).toEqual(["epoch 1", " 90%|#########"]));
    // from its start, when asked
    fireEvent.click(await screen.findByRole("button", { name: /从头加载/ }));
    await waitFor(() => expect(FakeES.all.length).toBe(2));
    expect(FakeES.all[0].closed).toBe(true);
    expect(FakeES.all[1].url).toBe("/api/jobs/abc12/logs?rank=0&follow=1&cr=1");
  });

  it("the earlier output is loaded by its button too (a short last piece gives nothing to scroll)", async () => {
    stubFetch({ "/api/jobs/abc12/logs": (u: URL) => (u.searchParams.has("before") ? piece("the long bar\n", 0, 5000) : piece("Done\n", 4995, 5000)) });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    await screen.findByText("Done");
    fireEvent.click(screen.getByRole("button", { name: /加载更早的输出/ }));
    expect(await screen.findByText("the long bar")).toBeTruthy();
  });

  it("a running job's ranks are followed in one stream; opened again, it does not say its lines twice", async () => {
    stubFetch({});
    const running = job({ phase: "Running", ranks: [{ rank: 0, node: "g1", phase: "Running" }, { rank: 1, node: "g2", phase: "Succeeded" }] });
    renderWithProviders(<LogViewer job={running} rank="all" attempt={1} />);
    await waitFor(() => expect(FakeES.all.length).toBe(1));
    expect(FakeES.all[0].url).toBe("/api/jobs/abc12/logs?rank=all&follow=1&cr=1&tailLines=5000");
    const rows = () => Array.from(log().querySelectorAll("[data-line]")).map((r) => r.textContent);
    act(() => {
      FakeES.all[0].say("line.0", "zero");
      FakeES.all[0].say("line.1", "one, ended already");
    });
    await waitFor(() => expect(rows()).toEqual(["0│ zero", "1│ one, ended already"]));
    // the stream ends (a rank's log did): it is opened again, and replays
    act(() => FakeES.all[0].fail());
    expect(FakeES.all[0].closed).toBe(true);
    await waitFor(() => expect(FakeES.all.length).toBe(2), { timeout: 3000 });
    await waitFor(() => expect(rows()).toEqual([])); // what was shown goes as it opens
    act(() => {
      FakeES.all[1].say("line.0", "zero");
      FakeES.all[1].say("line.0", "zero again");
    });
    await waitFor(() => expect(rows()).toEqual(["0│ zero", "0│ zero again"]));
  });

  it("all ranks together: each line says its rank; an ended job's ranks come one after another", async () => {
    stubFetch({ "/api/jobs/abc12/logs": (u: URL) => piece(`out of ${u.searchParams.get("rank")}\n`, 0, 9) });
    renderWithProviders(<LogViewer job={job()} rank="all" attempt={1} />);
    expect(await screen.findByText("out of 1")).toBeTruthy();
    const rows = Array.from(log().querySelectorAll("[data-line]")).map((r) => r.textContent);
    expect(rows).toEqual(["0│ out of 0", "1│ out of 1"]);
    expect(screen.queryByRole("link", { name: "下载" })).toBeNull();
  });

  it("with the socket, a running job's output comes over it: no stream of its own", async () => {
    stubFetch({});
    const socket = fakeSocket();
    const running = job({ phase: "Running", ranks: [{ rank: 0, node: "g1", phase: "Running" }, { rank: 1, node: "g2", phase: "Running" }] });
    renderWithProviders(<OnJobPage><LogViewer job={running} rank="all" attempt={1} /></OnJobPage>, { socket });
    act(() => lastWS().open());
    expect(FakeES.all).toHaveLength(0);
    const sub = lastWS().subs().find((m) => m.topic === "job.output")!;
    expect(sub.params).toEqual({ id: "abc12", ranks: "all", tailLines: 5000 });
    const rows = () => Array.from(log().querySelectorAll("[data-line]")).map((r) => r.textContent);
    act(() => {
      lastWS().say({ id: sub.id, event: "line.0", text: "zero" });
      lastWS().say({ id: sub.id, event: "cr.1", text: " 10%" });
      lastWS().say({ id: sub.id, event: "part.1", text: " 90%" });
    });
    await waitFor(() => expect(rows()).toEqual(["0│ zero", "1│  90%"]));
    // it fell behind (lines were dropped for it): said in the output, which goes on — it is not asked for again
    // (a job that prints faster than the page reads would only fall behind again, each time opening its logs anew)
    act(() => lastWS().say({ id: sub.id, behind: true }));
    act(() => lastWS().say({ id: sub.id, event: "line.0", text: "after" }));
    await waitFor(() => expect(rows().some((r) => /没有显示/.test(r ?? ""))).toBe(true));
    expect(rows()[rows().length - 1]).toBe("0│ after");
    expect(lastWS().subs().filter((m) => m.topic === "job.output")).toHaveLength(1);
    const again = sub.id;
    // the stream ends (a rank's log did): asked for again a moment later
    act(() => lastWS().say({ id: again, error: { status: 0, code: "ENDED", message: "the stream ended" } }));
    await waitFor(() => expect(lastWS().subs().filter((m) => m.topic === "job.output")).toHaveLength(2), { timeout: 3000 });
  });

  it("a socket that is away is not waited for: the output comes by its own stream, and over the socket again once it is back", async () => {
    stubFetch({});
    const socket = fakeSocket();
    const running = job({ phase: "Running", ranks: [{ rank: 0, node: "g1", phase: "Running" }] });
    renderWithProviders(<OnJobPage><LogViewer job={running} rank={0} attempt={1} /></OnJobPage>, { socket });
    act(() => lastWS().open());
    expect(FakeES.all).toHaveLength(0);
    act(() => lastWS().drop());
    await waitFor(() => expect(FakeES.all.length).toBe(1));
    expect(FakeES.all[0].url).toBe("/api/jobs/abc12/logs?rank=0&follow=1&cr=1&tailLines=5000");
    await waitFor(() => expect(lastWS().readyState).toBe(0), { timeout: 3000 }); // it tries again
    act(() => lastWS().open());
    await waitFor(() => expect(FakeES.all[0].closed).toBe(true));
    expect(lastWS().subs().some((m) => m.topic === "job.output")).toBe(true);
  });

  it("with the socket, one rank is asked for by its number, and from its start without tailLines", async () => {
    stubFetch({});
    const socket = fakeSocket();
    const running = job({ phase: "Running", ranks: [{ rank: 0, node: "g1", phase: "Running" }] });
    renderWithProviders(<OnJobPage><LogViewer job={running} rank={0} attempt={1} /></OnJobPage>, { socket });
    act(() => lastWS().open());
    const sub = lastWS().subs().find((m) => m.topic === "job.output")!;
    expect(sub.params).toEqual({ id: "abc12", ranks: 0, tailLines: 5000 });
    act(() => lastWS().say({ id: sub.id, event: "line", text: "epoch 1" }));
    await waitFor(() => expect(Array.from(log().querySelectorAll("[data-line]")).map((r) => r.textContent)).toEqual(["epoch 1"]));
    fireEvent.click(await screen.findByRole("button", { name: /从头加载/ }));
    await waitFor(() => expect(lastWS().subs().filter((m) => m.topic === "job.output")).toHaveLength(2));
    expect(lastWS().subs().filter((m) => m.topic === "job.output")[1].params).toEqual({ id: "abc12", ranks: 0 });
  });

  it("search marks what is loaded and counts it; a log only partly loaded can be searched whole on the server", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12/logs": (u: URL) =>
        u.searchParams.has("grep")
          ? { matches: [{ at: 120, line: "early loss 9.9" }, { at: 4100, line: "step 1 loss 2.0" }], more: false }
          : u.searchParams.has("before")
            ? piece("early loss 9.9\nother\n", 100, 5000)
            : piece("step 1 loss 2.0\nnothing\nstep 2 Loss 1.5\n", 4000, 5000),
    });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    await screen.findByText("nothing");
    fireEvent.change(screen.getByLabelText("在输出里搜索"), { target: { value: "loss" } });
    expect(await screen.findByText("1 / 2 处")).toBeTruthy();
    expect(log().querySelectorAll("span[style*='background']").length).toBe(2);
    fireEvent.click(screen.getByRole("button", { name: "下一处" }));
    expect(await screen.findByText("2 / 2 处")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "搜索整个日志" }));
    const found = await screen.findByRole("list", { name: "整个日志里的结果" });
    expect(calls.some((c) => c.url.searchParams.get("grep") === "loss")).toBe(true);
    fireEvent.click(await screen.findByRole("listitem", { name: "" , hidden: false }).catch(() => found.querySelector("button")!));
    expect(await screen.findByText("other")).toBeTruthy(); // the piece around the found line
    expect(calls.some((c) => c.url.searchParams.get("before") === String(Math.min(5000, 120 + (256 << 10) / 2)))).toBe(true);
  });

  it("自动换行 wraps long lines; 全屏 fills the window", async () => {
    stubFetch({ "/api/jobs/abc12/logs": () => piece("a long line\n", 0, 12) });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    const row = (await screen.findByText("a long line")).closest("[data-line]")!;
    expect(row.className).toContain("whitespace-pre");
    expect(row.className).not.toContain("whitespace-pre-wrap");
    fireEvent.click(screen.getByRole("button", { name: "自动换行" }));
    expect(screen.getByText("a long line").closest("[data-line]")!.className).toContain("whitespace-pre-wrap");
    fireEvent.click(screen.getByRole("button", { name: "全屏" }));
    expect(screen.getByRole("button", { name: "退出全屏" })).toBeTruthy();
  });

  it("the output's colours are the theme's: no fixed colour in its code", () => {
    const sources = import.meta.glob(["/src/features/queue/LogViewer.tsx", "/src/features/queue/logLines.ts"], { query: "?raw", import: "default", eager: true }) as Record<string, string>;
    const fixed = Object.entries(sources).flatMap(([file, text]) =>
      text.split("\n").flatMap((line, i) => (/#[0-9a-fA-F]{3,8}\b|rgba?\(\d/.test(line) ? [`${file}:${i + 1}: ${line.trim()}`] : [])),
    );
    expect(fixed).toEqual([]);
  });

  it("scrolled up a little near the end, it lets go at once and is not pulled back; at the end again, it follows", async () => {
    stubFetch({});
    const running = job({ phase: "Running", ranks: [{ rank: 0, node: "g1", phase: "Running" }] });
    renderWithProviders(<LogViewer job={running} rank={0} attempt={1} />);
    const box = await screen.findByRole("log", { name: "输出" });
    const size = (top: number) => {
      Object.defineProperty(box, "scrollHeight", { value: 1000, configurable: true });
      Object.defineProperty(box, "clientHeight", { value: 200, configurable: true });
      box.scrollTop = top;
      fireEvent.scroll(box);
    };
    const following = () => screen.getByRole("button", { name: "跟随最新" }).getAttribute("aria-pressed");
    size(800); // at the end
    expect(following()).toBe("true");
    size(790); // up by less than a line: still within the slack of the end
    expect(following()).toBe("false");
    expect(box.scrollTop).toBe(790); // not pulled back down
    size(800);
    expect(following()).toBe("true");
  });
});
