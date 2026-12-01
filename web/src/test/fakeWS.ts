// A WebSocket the tests drive by hand, and a Socket over it.
import { Socket } from "../data/ws/socket";

export class FakeWS {
  static all: FakeWS[] = [];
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
  /** the console says hello (its clock at `now`) */
  open(now = new Date().toISOString()) {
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
  /** the id of the latest sub of topic not let go since */
  idOf(topic: string): string {
    const gone = new Set(this.sent.filter((m) => m.op === "unsub").map((m) => m.id));
    const live = this.subs().filter((m) => m.topic === topic && !gone.has(m.id));
    return String(live[live.length - 1]?.id ?? "");
  }
  /** answer the live sub of topic */
  answer(topic: string, data: unknown) {
    this.say({ id: this.idOf(topic), data });
  }
}

export const lastWS = () => FakeWS.all[FakeWS.all.length - 1];

/** fakeSocket: a Socket whose connections are FakeWS (FakeWS.all starts empty). */
export function fakeSocket(): Socket {
  FakeWS.all = [];
  return new Socket({ url: "ws://console/api/ws", WS: FakeWS as unknown as typeof WebSocket });
}
