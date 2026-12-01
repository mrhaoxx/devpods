import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Socket } from "./socket";

/** A WebSocket the test drives by hand. */
class FakeWS {
  static all: FakeWS[] = [];
  static readonly OPEN = 1;
  readyState = 0;
  sent: Array<Record<string, unknown>> = [];
  onopen: (() => void) | null = null;
  onmessage: ((m: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(public url: string) {
    FakeWS.all.push(this);
  }
  send(data: string) {
    this.sent.push(JSON.parse(data));
  }
  close() {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.onclose?.();
  }
  // the test's side
  open(now = "2026-12-01T00:00:00Z") {
    this.readyState = 1;
    this.onopen?.();
    this.say({ op: "hello", now });
  }
  say(msg: unknown) {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
  drop() {
    this.readyState = 3;
    this.onclose?.();
  }
  subs() {
    return this.sent.filter((m) => m.op === "sub");
  }
}
const last = () => FakeWS.all[FakeWS.all.length - 1];
const make = () => new Socket({ url: "ws://console/api/ws", WS: FakeWS as unknown as typeof WebSocket });

beforeEach(() => {
  FakeWS.all = [];
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-01T00:00:00Z"));
});
afterEach(() => vi.useRealTimers());

describe("Socket", () => {
  it("opens on the first subscription and sends it once the console says hello", () => {
    const s = make();
    expect(FakeWS.all).toHaveLength(0);
    expect(s.status()).toBe("off");
    const onData = vi.fn();
    s.subscribe("jobs", { mine: true }, { onData });
    expect(s.status()).toBe("connecting");
    expect(last().sent).toHaveLength(0);
    last().open();
    expect(s.status()).toBe("live");
    const sub = last().subs()[0];
    expect(sub).toMatchObject({ op: "sub", topic: "jobs", params: { mine: true } });
    last().say({ id: sub.id, data: { items: [1] } });
    expect(onData).toHaveBeenCalledWith({ items: [1] });
  });

  it("sends a subscription made while open at once, and lets go of it", () => {
    const s = make();
    s.subscribe("cluster", {}, { onData: vi.fn() });
    last().open();
    const off = s.subscribe("job", { id: "j1" }, { onData: vi.fn() });
    const sub = last().subs()[1];
    expect(sub).toMatchObject({ topic: "job", params: { id: "j1" } });
    off();
    expect(last().sent[last().sent.length - 1]).toEqual({ op: "unsub", id: sub.id });
  });

  it("drops an answer for a subscription already let go", () => {
    const s = make();
    const onData = vi.fn();
    s.subscribe("cluster", {}, { onData: vi.fn() });
    const off = s.subscribe("jobs", { q: "a" }, { onData });
    last().open();
    const id = last().subs()[1].id;
    off();
    last().say({ id, data: { late: true } });
    expect(onData).not.toHaveBeenCalled();
  });

  it("comes back after a drop and sends its subscriptions again", () => {
    const s = make();
    const onData = vi.fn();
    const changes: string[] = [];
    s.onStatus(() => changes.push(s.status()));
    s.subscribe("jobs", { mine: true }, { onData });
    last().open();
    const firstID = last().subs()[0].id;
    last().drop();
    expect(s.status()).toBe("reconnecting");
    vi.advanceTimersByTime(1000);
    expect(FakeWS.all).toHaveLength(2);
    last().open();
    expect(s.status()).toBe("live");
    const again = last().subs()[0];
    expect(again).toMatchObject({ topic: "jobs", params: { mine: true } });
    expect(again.id).not.toBe(firstID);
    // an answer under the old connection's id is nobody's now
    last().say({ id: firstID, data: "old" });
    expect(onData).not.toHaveBeenCalled();
    last().say({ id: again.id, data: "new" });
    expect(onData).toHaveBeenCalledWith("new");
    expect(changes).toEqual(["connecting", "live", "reconnecting", "live"]);
  });

  it("backs off 1 s, 2 s, 4 s … to 30 s, and starts over once it has been heard", () => {
    const s = make();
    s.subscribe("jobs", {}, { onData: vi.fn() });
    const waits = [1000, 2000, 4000, 8000, 16000, 30000, 30000];
    for (const w of waits) {
      const n = FakeWS.all.length;
      last().drop();
      vi.advanceTimersByTime(w - 1);
      expect(FakeWS.all).toHaveLength(n);
      vi.advanceTimersByTime(1);
      expect(FakeWS.all).toHaveLength(n + 1);
    }
    last().open();
    const n = FakeWS.all.length;
    last().drop();
    vi.advanceTimersByTime(1000);
    expect(FakeWS.all).toHaveLength(n + 1);
  });

  it("knows how far the console's clock is from this one's", () => {
    const s = make();
    s.subscribe("jobs", {}, { onData: vi.fn() });
    expect(s.offset()).toBe(0);
    last().open("2026-12-01T00:01:30Z"); // the console is 90 s ahead
    expect(s.offset()).toBe(90_000);
  });

  it("says when it was last heard from", () => {
    const s = make();
    s.subscribe("jobs", {}, { onData: vi.fn() });
    expect(s.lastHeard()).toBe(0);
    last().open();
    vi.advanceTimersByTime(4000);
    last().say({ op: "pong" });
    expect(s.lastHeard()).toBe(Date.now());
  });

  it("pings every 25 s while open", () => {
    const s = make();
    s.subscribe("jobs", {}, { onData: vi.fn() });
    last().open();
    vi.advanceTimersByTime(25_000);
    expect(last().sent.filter((m) => m.op === "ping")).toHaveLength(1);
  });

  it("closes 5 s after its last subscription is let go, and not if one comes meanwhile", () => {
    const s = make();
    const off = s.subscribe("jobs", {}, { onData: vi.fn() });
    last().open();
    off();
    vi.advanceTimersByTime(4000);
    const off2 = s.subscribe("cluster", {}, { onData: vi.fn() });
    vi.advanceTimersByTime(10_000);
    expect(last().readyState).toBe(1);
    off2();
    vi.advanceTimersByTime(5000);
    expect(last().readyState).toBe(3);
    expect(s.status()).toBe("off");
    vi.advanceTimersByTime(60_000);
    expect(FakeWS.all).toHaveLength(1); // nothing to come back for
  });

  it("passes a subscription's end, events and falling behind to it; an ended one is not sent again", () => {
    const s = make();
    const h = { onData: vi.fn(), onError: vi.fn(), onEvent: vi.fn(), onBehind: vi.fn() };
    s.subscribe("job.output", { id: "j1", ranks: "all" }, h);
    s.subscribe("cluster", {}, { onData: vi.fn() });
    last().open();
    const id = last().subs()[0].id;
    last().say({ id, event: "line.3", text: "hello" });
    last().say({ id, behind: true });
    last().say({ id, error: { status: 0, code: "ENDED", message: "the stream ended" } });
    expect(h.onEvent).toHaveBeenCalledWith("line.3", "hello");
    expect(h.onBehind).toHaveBeenCalledTimes(1);
    expect(h.onError).toHaveBeenCalledWith({ status: 0, code: "ENDED", message: "the stream ended" });
    last().drop();
    vi.advanceTimersByTime(1000);
    last().open();
    expect(last().subs().map((m) => m.topic)).toEqual(["cluster"]);
  });

  it("a socket that has gone silent — nothing heard for 40 s though it pings — is taken as lost", () => {
    const s = make();
    s.subscribe("jobs", {}, { onData: vi.fn() });
    last().open();
    // pongs come: it stays
    for (let i = 0; i < 3; i++) {
      vi.advanceTimersByTime(25_000);
      last().say({ op: "pong" });
    }
    expect(s.status()).toBe("live");
    expect(FakeWS.all).toHaveLength(1);
    // they stop (the laptop slept, the network went without a word)
    vi.advanceTimersByTime(25_000);
    expect(s.status()).toBe("live");
    vi.advanceTimersByTime(25_000);
    expect(s.status()).toBe("reconnecting");
    expect(last().readyState).toBe(3);
    vi.advanceTimersByTime(1000);
    expect(FakeWS.all).toHaveLength(2);
  });

  it("reconnect() lets the connection go and opens another at once: who the viewer is, is asked anew", () => {
    const s = make();
    s.subscribe("jobs", {}, { onData: vi.fn() });
    last().open();
    s.reconnect();
    expect(FakeWS.all[0].readyState).toBe(3);
    expect(FakeWS.all).toHaveLength(2);
    expect(s.status()).toBe("reconnecting");
    last().open();
    expect(last().subs()).toHaveLength(1);
    // with nothing subscribed it does nothing
    const idle = make();
    idle.reconnect();
    expect(idle.status()).toBe("off");
  });

  it("a console that never answers is not waited on with a mark: off after three tries, tried on quietly", () => {
    const s = make();
    s.subscribe("jobs", {}, { onData: vi.fn() });
    expect(s.status()).toBe("connecting");
    last().drop();
    vi.advanceTimersByTime(1000);
    last().drop();
    vi.advanceTimersByTime(2000);
    expect(s.status()).toBe("reconnecting");
    last().drop();
    expect(s.status()).toBe("off");
    vi.advanceTimersByTime(4000);
    expect(FakeWS.all).toHaveLength(4); // still tried
    last().open();
    expect(s.status()).toBe("live");
    // once it has been there, its loss is said
    last().drop();
    expect(s.status()).toBe("reconnecting");
  });

  it("is off where there are no WebSockets", () => {
    const s = new Socket({ url: "ws://console/api/ws", WS: undefined as unknown as typeof WebSocket });
    s.subscribe("jobs", {}, { onData: vi.fn() });
    expect(s.status()).toBe("off");
  });
});
