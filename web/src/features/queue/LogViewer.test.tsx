import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { LogViewer } from "./LogViewer";
import { forgetAll, rankPrefix } from "./logFeed";
import { useTopic } from "../../data/ws/hooks";
import { fakeSocket, lastWS } from "../../test/fakeWS";
import { renderWithProviders, stubFetch } from "../../test/render";
import type { Job } from "../../data/api";

// a stand-in for xterm: what is written to it, where its view is
const xt = vi.hoisted(() => {
  type Fn = () => void;
  class FakeTerm {
    static all: FakeTerm[] = [];
    written = "";
    resets = 0;
    cols = 100;
    rows = 30;
    disposed = false;
    buffer = { active: { viewportY: 0, baseY: 0 } };
    scrollers = new Set<Fn>();
    parsed = new Set<Fn>();
    constructor(public options: Record<string, unknown>) {
      FakeTerm.all.push(this);
    }
    loadAddon() {}
    open() {}
    dispose() {
      this.disposed = true;
    }
    write(s: string, cb?: Fn) {
      this.written += s;
      // the terminal grows a line for each newline; at its end it stays there
      const lines = (s.match(/\n/g) ?? []).length;
      const atEnd = this.buffer.active.viewportY >= this.buffer.active.baseY;
      this.buffer.active.baseY += lines;
      if (atEnd) this.buffer.active.viewportY = this.buffer.active.baseY;
      cb?.();
      this.parsed.forEach((f) => f());
    }
    reset() {
      this.written = "";
      this.resets++;
      this.buffer.active = { viewportY: 0, baseY: 0 };
    }
    scrollToBottom() {
      this.buffer.active.viewportY = this.buffer.active.baseY;
      this.scrollers.forEach((f) => f());
    }
    scrollToLine(n: number) {
      this.buffer.active.viewportY = n;
      this.scrollers.forEach((f) => f());
    }
    resize(c: number, r: number) {
      this.cols = c;
      this.rows = r;
    }
    onScroll(fn: Fn) {
      this.scrollers.add(fn);
      return { dispose: () => this.scrollers.delete(fn) };
    }
    onWriteParsed(fn: Fn) {
      this.parsed.add(fn);
      return { dispose: () => this.parsed.delete(fn) };
    }
    /** the person scrolls the view to line y */
    userScroll(y: number) {
      this.scrollToLine(y);
    }
  }
  class FakeSearch {
    static last: FakeSearch;
    found: { q: string; back: boolean; incremental?: boolean }[] = [];
    results: ((r: { resultIndex: number; resultCount: number }) => void) | null = null;
    constructor() {
      FakeSearch.last = this;
    }
    findNext(q: string, o?: { incremental?: boolean }) {
      this.found.push({ q, back: false, incremental: o?.incremental });
      return true;
    }
    findPrevious(q: string) {
      this.found.push({ q, back: true });
      return true;
    }
    clearDecorations() {}
    onDidChangeResults(fn: (r: { resultIndex: number; resultCount: number }) => void) {
      this.results = fn;
      return { dispose: () => {} };
    }
  }
  return { FakeTerm, FakeSearch };
});
vi.mock("@xterm/xterm", () => ({ Terminal: xt.FakeTerm }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: class { fit() {} proposeDimensions() { return { cols: 100, rows: 30 }; } } }));
vi.mock("@xterm/addon-search", () => ({ SearchAddon: xt.FakeSearch }));
const term = () => xt.FakeTerm.all.filter((t) => !t.disposed).at(-1)!;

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
const running = (...ranks: number[]) => job({ phase: "Running", ranks: ranks.map((rank) => ({ rank, node: `g${rank}`, phase: "Running" })) });
const piece = (text: string, start: number, size: number) =>
  new Response(text, { status: 200, headers: { "Content-Type": "text/plain", "X-Log-Size": String(size), "X-Log-Start": String(start), "X-Log-End": String(start + text.length) } });
const followChip = () => screen.getByRole("button", { name: "跟随最新" });

describe("LogViewer", () => {
  beforeEach(() => {
    FakeES.all = [];
    xt.FakeTerm.all = [];
    vi.stubGlobal("EventSource", FakeES);
  });
  afterEach(() => {
    forgetAll();
    vi.unstubAllGlobals();
  });

  it("a kept log is written as it was printed; the piece before is put before it, from its button or its top in sight", async () => {
    const calls = stubFetch({
      "/api/jobs/abc12/logs": (u: URL) => (u.searchParams.has("before") ? piece("early one\n", 0, 5000) : piece("late \x1b[31mred\x1b[0m\nlast line\n", 4000, 5000)),
    });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    await waitFor(() => expect(term().written).toBe("late \x1b[31mred\x1b[0m\nlast line\n"));
    const first = calls.find((c) => c.url.pathname === "/api/jobs/abc12/logs")!;
    expect(first.url.searchParams.get("tail")).toBe(String(256 << 10));
    expect(first.url.searchParams.get("rank")).toBe("0");
    // its top in sight: the piece before
    act(() => term().userScroll(0));
    await waitFor(() => expect(term().written).toBe("early one\nlate \x1b[31mred\x1b[0m\nlast line\n"));
    expect(calls.some((c) => c.url.searchParams.get("before") === "4000")).toBe(true);
    expect(screen.queryByRole("button", { name: /加载更早的输出/ })).toBeNull(); // its start is loaded
    expect(screen.getByRole("link", { name: "下载" }).getAttribute("href")).toBe("/api/jobs/abc12/logs?rank=0");
  });

  it("the earlier output comes by its button too", async () => {
    stubFetch({ "/api/jobs/abc12/logs": (u: URL) => (u.searchParams.has("before") ? piece("the long bar\n", 0, 5000) : piece("Done\n", 4995, 5000)) });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    fireEvent.click(await screen.findByRole("button", { name: /加载更早的输出/ }));
    await waitFor(() => expect(term().written).toBe("the long bar\nDone\n"));
  });

  it("a running rank, over the socket, from its last lines: a progress bar redrawn in place; from its start when asked", async () => {
    stubFetch({});
    const socket = fakeSocket();
    renderWithProviders(<OnJobPage><LogViewer job={running(0)} rank={0} attempt={1} /></OnJobPage>, { socket });
    act(() => lastWS().open());
    expect(FakeES.all).toHaveLength(0);
    const sub = lastWS().subs().find((m) => m.topic === "job.output")!;
    expect(sub.params).toEqual({ id: "abc12", ranks: 0, tailLines: 5000 });
    act(() => {
      lastWS().say({ id: sub.id, event: "line", text: "epoch 1" });
      lastWS().say({ id: sub.id, event: "cr", text: " 10%|#" });
      lastWS().say({ id: sub.id, event: "part", text: " 90%|#####" });
    });
    await waitFor(() => expect(term().written).toBe("epoch 1\n 10%|#\r 90%|#####\x1b[K"));
    fireEvent.click(await screen.findByRole("button", { name: /从头加载/ }));
    await waitFor(() => expect(lastWS().subs().filter((m) => m.topic === "job.output")).toHaveLength(2));
    expect(lastWS().subs().filter((m) => m.topic === "job.output")[1].params).toEqual({ id: "abc12", ranks: 0 });
  });

  it("all ranks over the socket: each line after its rank; behind, it says so and goes on; ended, it is asked again and its replay replaces what was shown", async () => {
    stubFetch({});
    const socket = fakeSocket();
    renderWithProviders(<OnJobPage><LogViewer job={running(0, 1)} rank="all" attempt={1} /></OnJobPage>, { socket });
    act(() => lastWS().open());
    const sub = lastWS().subs().find((m) => m.topic === "job.output")!;
    expect(sub.params).toEqual({ id: "abc12", ranks: "all", tailLines: 5000 });
    act(() => {
      lastWS().say({ id: sub.id, event: "line.0", text: "zero" });
      lastWS().say({ id: sub.id, event: "cr.1", text: " 90%" });
      lastWS().say({ id: sub.id, event: "nl.1", text: "" });
    });
    await waitFor(() => expect(term().written).toBe(`${rankPrefix(0)}zero\n${rankPrefix(1)} 90%\n`));
    act(() => lastWS().say({ id: sub.id, behind: true }));
    await waitFor(() => expect(term().written).toMatch(/没有显示/));
    act(() => lastWS().say({ id: sub.id, error: { status: 0, code: "ENDED", message: "the stream ended" } }));
    await waitFor(() => expect(lastWS().subs().filter((m) => m.topic === "job.output")).toHaveLength(2), { timeout: 3000 });
    const again = lastWS().subs().filter((m) => m.topic === "job.output")[1];
    act(() => lastWS().say({ id: again.id, event: "line.0", text: "zero" }));
    await waitFor(() => expect(term().written).toBe(`${rankPrefix(0)}zero\n`)); // not said twice
    expect(xt.FakeTerm.all.every((t) => t.resets === 0)).toBe(true); // a new terminal, not one emptied in place
  });

  it("another rank and back: what was shown is there at once — its stream kept, not asked for again", async () => {
    stubFetch({});
    const socket = fakeSocket();
    const j = running(0, 1);
    // the page's rank picker, as the job page has it
    function Picked() {
      const [rank, setRank] = useState<number | "all">(0);
      return (
        <OnJobPage>
          <button type="button" onClick={() => setRank(rank === 0 ? 1 : 0)}>other rank</button>
          <LogViewer job={j} rank={rank} attempt={1} />
        </OnJobPage>
      );
    }
    renderWithProviders(<Picked />, { socket });
    act(() => lastWS().open());
    const sub0 = lastWS().subs().find((m) => m.topic === "job.output")!;
    act(() => lastWS().say({ id: sub0.id, event: "line", text: "zero says" }));
    await waitFor(() => expect(term().written).toBe("zero says\n"));
    fireEvent.click(screen.getByRole("button", { name: "other rank" }));
    await waitFor(() => expect(lastWS().subs().some((m) => m.topic === "job.output" && (m.params as { ranks: unknown }).ranks === 1)).toBe(true));
    await waitFor(() => expect(term().written).toBe(""));
    act(() => lastWS().say({ id: sub0.id, event: "line", text: "zero goes on" })); // said while not shown
    fireEvent.click(screen.getByRole("button", { name: "other rank" }));
    await waitFor(() => expect(term().written).toBe("zero says\nzero goes on\n"));
    expect(lastWS().subs().filter((m) => m.topic === "job.output" && (m.params as { ranks: unknown }).ranks === 0)).toHaveLength(1);
    // each shown in a terminal of its own: none emptied in place, which the browser's
    // clamped scroll would make xterm take for scrolling up (it would stop following)
    expect(xt.FakeTerm.all.filter((t) => !t.disposed)).toHaveLength(1);
    expect(xt.FakeTerm.all.every((t) => t.resets === 0)).toBe(true);
  });

  it("following is the view at the end: scrolled up it stays where it is as output comes; 跟随最新 brings it back", async () => {
    stubFetch({});
    const socket = fakeSocket();
    renderWithProviders(<OnJobPage><LogViewer job={running(0)} rank={0} attempt={1} /></OnJobPage>, { socket });
    act(() => lastWS().open());
    const sub = lastWS().subs().find((m) => m.topic === "job.output")!;
    act(() => {
      for (let i = 0; i < 40; i++) lastWS().say({ id: sub.id, event: "line", text: `line ${i}` });
    });
    await waitFor(() => expect(term().buffer.active.baseY).toBe(40));
    expect(followChip().getAttribute("aria-pressed")).toBe("true");
    act(() => term().userScroll(10));
    await waitFor(() => expect(followChip().getAttribute("aria-pressed")).toBe("false"));
    act(() => lastWS().say({ id: sub.id, event: "line", text: "more" }));
    await waitFor(() => expect(term().buffer.active.baseY).toBe(41));
    expect(term().buffer.active.viewportY).toBe(10); // where it was put
    expect(followChip().getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(followChip());
    expect(term().buffer.active.viewportY).toBe(41);
    expect(followChip().getAttribute("aria-pressed")).toBe("true");
  });

  it("a socket that is away is not waited for: the output comes by its own stream, opened again it replays, and over the socket once it is back", async () => {
    stubFetch({});
    const socket = fakeSocket();
    renderWithProviders(<OnJobPage><LogViewer job={running(0)} rank={0} attempt={1} /></OnJobPage>, { socket });
    act(() => lastWS().open());
    act(() => lastWS().drop());
    await waitFor(() => expect(FakeES.all.length).toBe(1));
    expect(FakeES.all[0].url).toBe("/api/jobs/abc12/logs?rank=0&follow=1&cr=1&tailLines=5000");
    await waitFor(() => expect(term().written).toBe("")); // opened
    act(() => FakeES.all[0].say("line", "one"));
    await waitFor(() => expect(term().written).toBe("one\n"));
    act(() => FakeES.all[0].fail());
    await waitFor(() => expect(FakeES.all.length).toBe(2), { timeout: 3000 });
    act(() => FakeES.all[1].onopen?.());
    act(() => FakeES.all[1].say("line", "one"));
    await waitFor(() => expect(term().written).toBe("one\n")); // replayed, not said twice
    await waitFor(() => expect(lastWS().readyState).toBe(0), { timeout: 3000 }); // it tries again
    act(() => lastWS().open());
    await waitFor(() => expect(lastWS().subs().some((m) => m.topic === "job.output")).toBe(true));
  });

  it("an ended job's ranks, all together: one after another, each line after its rank", async () => {
    stubFetch({ "/api/jobs/abc12/logs": (u: URL) => piece(`out of ${u.searchParams.get("rank")}\n`, 0, 9) });
    renderWithProviders(<LogViewer job={job()} rank="all" attempt={1} />);
    await waitFor(() => expect(term().written).toBe(`${rankPrefix(0)}out of 0\n${rankPrefix(1)}out of 1\n`));
    expect(screen.queryByRole("link", { name: "下载" })).toBeNull();
  });

  it("search finds in the terminal and counts; a log only partly loaded can be searched whole on the server", async () => {
    stubFetch({
      "/api/jobs/abc12/logs": (u: URL) =>
        u.searchParams.has("grep") ? { matches: [{ at: 10, line: "loss nan at step 7" }], more: false } : piece("loss 1.0\nloss 0.5\n", 100, 200),
    });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    await waitFor(() => expect(term().written).not.toBe(""));
    fireEvent.change(screen.getByLabelText("在输出里搜索"), { target: { value: "loss" } });
    expect(xt.FakeSearch.last.found.at(-1)).toEqual({ q: "loss", back: false, incremental: true });
    act(() => xt.FakeSearch.last.results?.({ resultIndex: 0, resultCount: 2 }));
    expect(await screen.findByText("1 / 2 处")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "上一处" }));
    expect(xt.FakeSearch.last.found.at(-1)).toMatchObject({ q: "loss", back: true });
    fireEvent.click(screen.getByRole("button", { name: "搜索整个日志" }));
    expect(await screen.findByText("loss nan at step 7")).toBeTruthy();
  });

  it("自动换行 off: a wide terminal, scrolled across; 全屏 fills the window", async () => {
    stubFetch({ "/api/jobs/abc12/logs": piece("x\n", 0, 2) });
    renderWithProviders(<LogViewer job={job()} rank={0} attempt={1} />);
    await waitFor(() => expect(term().written).toBe("x\n"));
    expect(term().cols).toBe(100);
    fireEvent.click(screen.getByRole("button", { name: "自动换行" }));
    await waitFor(() => expect(term().cols).toBe(400));
    fireEvent.click(screen.getByRole("button", { name: "全屏" }));
    expect(screen.getByRole("log", { name: "输出" }).closest(".fixed")).toBeTruthy();
  });

  it("the terminal's colours are the theme's: no fixed colour in its code", () => {
    const sources = import.meta.glob(["/src/features/queue/LogViewer.tsx", "/src/features/queue/logFeed.ts"], { query: "?raw", import: "default", eager: true }) as Record<string, string>;
    const fixed = Object.entries(sources).flatMap(([file, text]) =>
      text.split("\n").flatMap((line, i) => (/#[0-9a-fA-F]{3,8}\b|rgba?\(\d/.test(line) ? [`${file}:${i + 1}: ${line.trim()}`] : [])),
    );
    expect(fixed).toEqual([]);
    expect(sources["/src/features/queue/LogViewer.tsx"]).toMatch(/termTheme/);
  });
});
