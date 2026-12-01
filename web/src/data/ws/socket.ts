// The console's socket (design 2026-12-01): one WebSocket a tab, on which
// pages subscribe to topics. A topic is a request of the API the console
// answers again whenever its answer changes; each answer arrives whole.
// The socket opens with the first subscription, comes back by itself when
// it is lost (sending every live subscription again: first answers restore
// the pages), and closes a little after the last one is let go.

export type SocketStatus = "off" | "connecting" | "live" | "reconnecting";
export type SocketError = { status: number; code: string; message: string };
export type SubHandlers = {
  onData(data: unknown): void;
  /** The subscription is over (what its request would have said; a stream that ended: code ENDED). */
  onError?(e: SocketError): void;
  /** A stream topic's event (a job's output). */
  onEvent?(event: string, text: string): void;
  /** Events of a stream topic were dropped for this reader. */
  onBehind?(): void;
};

type Sub = { topic: string; params: unknown; h: SubHandlers; id?: string; over?: boolean };
type Msg = { op?: string; now?: string; id?: string; data?: unknown; error?: SocketError; event?: string; text?: string; behind?: boolean };

const PING_MS = 25_000;
const IDLE_MS = 5_000;
const MAX_DELAY_MS = 30_000;
/** nothing heard for this long though it pings: the connection is dead without having said so (a laptop that slept, a network gone) */
const SILENT_MS = 40_000;
/** so many tries without the console ever answering: not a loss to tell of — off, and tried on quietly */
const QUIET_AFTER = 3;

export class Socket {
  private url: string;
  private WS: typeof WebSocket | undefined;
  private ws: WebSocket | null = null;
  private subs = new Set<Sub>();
  private byID = new Map<string, Sub>();
  private seq = 0;
  private state: SocketStatus = "off";
  private heard = 0;
  private skew = 0;
  private delay = 1000;
  private retry: ReturnType<typeof setTimeout> | undefined;
  private idle: ReturnType<typeof setTimeout> | undefined;
  private ping: ReturnType<typeof setInterval> | undefined;
  private listeners = new Set<() => void>();
  private everLive = false;
  private fails = 0;

  constructor(d: { url: string; WS?: typeof WebSocket }) {
    this.url = d.url;
    this.WS = "WS" in d ? d.WS : typeof WebSocket === "undefined" ? undefined : WebSocket;
  }

  status(): SocketStatus {
    return this.state;
  }
  /** When the last message of any kind arrived (ms), 0 if never. */
  lastHeard(): number {
    return this.heard;
  }
  /** The console's clock less this one's, as of the last hello (ms). */
  offset(): number {
    return this.skew;
  }
  /** usable: there are WebSockets here, and the console has not been tried in vain (never once answering). */
  usable(): boolean {
    return !!this.WS && (this.everLive || this.fails < QUIET_AFTER);
  }
  onStatus(fn: () => void): () => void {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  /** subscribe opens the socket if need be; returns the unsubscribe. */
  subscribe(topic: string, params: unknown, h: SubHandlers): () => void {
    const sub: Sub = { topic, params, h };
    this.subs.add(sub);
    clearTimeout(this.idle);
    if (this.state === "live") this.sendSub(sub);
    else if (!this.ws && this.retry === undefined) this.connect(false);
    return () => {
      if (!this.subs.delete(sub)) return;
      if (sub.id) {
        this.byID.delete(sub.id);
        if (this.state === "live" && !sub.over) this.send({ op: "unsub", id: sub.id });
      }
      if (this.subs.size === 0) this.idle = setTimeout(() => this.rest(), IDLE_MS);
    };
  }

  private set(state: SocketStatus) {
    if (state === this.state) return;
    this.state = state;
    for (const fn of [...this.listeners]) fn();
  }

  private send(msg: unknown) {
    this.ws?.send(JSON.stringify(msg));
  }

  private sendSub(sub: Sub) {
    sub.id = String(++this.seq);
    this.byID.set(sub.id, sub);
    this.send({ op: "sub", id: sub.id, topic: sub.topic, params: sub.params });
  }

  private connect(again: boolean) {
    this.retry = undefined;
    if (!this.WS) return; // no WebSockets here: off, and the pages poll
    if (this.everLive || this.fails < QUIET_AFTER) this.set(again ? "reconnecting" : "connecting");
    const ws = new this.WS(this.url);
    this.ws = ws;
    ws.onmessage = (m) => this.on(ws, m.data as string);
    ws.onclose = () => this.lost(ws);
    ws.onerror = () => {}; // a close follows
  }

  /** rest: nothing is subscribed any more — closed, and not opened again until something is. */
  private rest() {
    if (this.subs.size > 0) return;
    clearTimeout(this.retry);
    this.retry = undefined;
    const ws = this.ws;
    this.ws = null;
    this.quiet();
    this.set("off");
    ws?.close();
  }

  private quiet() {
    clearInterval(this.ping);
    this.ping = undefined;
    this.byID.clear();
  }

  private lost(ws: WebSocket) {
    if (this.ws !== ws) return; // one already let go
    this.ws = null;
    this.quiet();
    if (this.subs.size === 0) {
      this.set("off");
      return;
    }
    // a console that has never answered (it has no socket, a proxy does
    // not pass it) is not a loss to tell of: off, the pages poll, and it
    // is tried on quietly
    if (!this.everLive && ++this.fails >= QUIET_AFTER) this.set("off");
    else this.set("reconnecting");
    this.retry = setTimeout(() => this.connect(true), this.delay);
    this.delay = Math.min(this.delay * 2, MAX_DELAY_MS);
  }

  /** reconnect lets the connection go and opens another at once: who the
   *  viewer is, is asked anew (they signed out, or in as another). */
  reconnect() {
    if (this.subs.size === 0) return;
    clearTimeout(this.retry);
    this.retry = undefined;
    const ws = this.ws;
    this.ws = null;
    this.quiet();
    ws?.close();
    this.connect(true);
  }

  private on(ws: WebSocket, raw: string) {
    if (this.ws !== ws) return;
    let m: Msg;
    try {
      m = JSON.parse(raw) as Msg;
    } catch {
      return;
    }
    this.heard = Date.now();
    if (m.op === "hello") {
      const at = m.now ? Date.parse(m.now) : NaN;
      this.skew = Number.isNaN(at) ? 0 : at - Date.now();
      this.delay = 1000;
      this.everLive = true;
      this.fails = 0;
      this.set("live");
      // every live subscription, under this connection's ids
      for (const sub of this.subs) if (!sub.over) this.sendSub(sub);
      clearInterval(this.ping);
      this.ping = setInterval(() => {
        if (Date.now() - this.heard > SILENT_MS) {
          ws.close(); // silent: lost (a browser may take long to say so itself)
          this.lost(ws);
          return;
        }
        this.send({ op: "ping" });
      }, PING_MS);
      return;
    }
    const sub = m.id ? this.byID.get(m.id) : undefined;
    if (!sub) return; // a pong, or an answer for one already let go
    if (m.error) {
      sub.over = true;
      this.byID.delete(m.id!);
      sub.h.onError?.(m.error);
    } else if (m.behind) {
      sub.h.onBehind?.();
    } else if (m.event !== undefined) {
      sub.h.onEvent?.(m.event, m.text ?? "");
    } else if (m.data !== undefined) {
      sub.h.onData(m.data);
    }
  }
}

/** socketURL: the console's socket, of the page's own origin. */
export function socketURL(loc: { protocol: string; host: string } = window.location): string {
  return `${loc.protocol === "https:" ? "wss:" : "ws:"}//${loc.host}/api/ws`;
}
