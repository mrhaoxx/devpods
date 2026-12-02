// A job's output as a terminal shows it (design 2026-12-02): the stream's
// events turned back into what the ranks printed, and kept apart from the
// view — per choice of what is shown (a job, one rank or all of them, an
// attempt, from its last lines or its start) — so a view shown again
// (another rank and back, another page and back) has it at once, and the
// stream behind it stays open a while after the last view has gone.

/** how the server says a piece of output ended (sseLines, ?cr=1) */
export type LineEvent = "line" | "cr" | "nl" | "part";

const ERASE = "\x1b[K"; // to the end of the line

/**
 * RankText: one rank's events as the text a terminal is given. A line
 * ends with \n; one drawn again (cr) with \r — what comes next overwrites
 * it, as in a terminal, and what is left of a longer one is erased; a part
 * is what of the open line has not been written yet.
 */
export class RankText {
  private open = ""; // what of the open line is written
  private afterCR = false; // the line was returned to: what is written over it erases the rest

  event(kind: LineEvent, text: string): string {
    switch (kind) {
      case "part": {
        const out = this.rest(text);
        this.open = text;
        return out;
      }
      case "line": {
        const out = this.rest(text) + "\n";
        this.open = "";
        this.afterCR = false;
        return out;
      }
      case "cr": {
        const out = this.rest(text) + "\r";
        this.open = "";
        this.afterCR = true;
        return out;
      }
      case "nl":
        this.open = "";
        this.afterCR = false;
        return "\n";
    }
  }

  // what of text is not written yet (the open line drawn anew where it is not what was written)
  private rest(text: string): string {
    let out = text.startsWith(this.open) ? text.slice(this.open.length) : "\r" + text;
    if (this.afterCR && out) {
      out += ERASE;
      this.afterCR = false;
    }
    return out;
  }
}

// each rank's colour: the terminal's own (the theme's), not fixed ones
const RANK_SGR = ["36", "35", "33", "32", "34", "31", "96", "95"];
export const rankPrefix = (rank: number) => `\x1b[${RANK_SGR[rank % RANK_SGR.length]}m${rank}│\x1b[0m `;

/**
 * AllText: all ranks in one terminal — each line whole, after its rank:
 * a line drawn again (a progress bar) shown as it stands when it ends,
 * what is not ended yet not at all (pick the rank to watch it live).
 */
export class AllText {
  private drawn = new Map<number, string>(); // a rank's line returned to (cr), as it stands

  event(rank: number, kind: LineEvent, text: string): string {
    switch (kind) {
      case "line":
        this.drawn.delete(rank);
        return rankPrefix(rank) + text + "\n";
      case "cr":
        this.drawn.set(rank, text);
        return "";
      case "nl": {
        const t = this.drawn.get(rank);
        this.drawn.delete(rank);
        return t === undefined ? "" : rankPrefix(rank) + t + "\n";
      }
      case "part":
        return "";
    }
  }
}

/** keptText: a kept log of one rank (all: after its rank) as the terminal is given it */
export function keptText(text: string, rank: number | null): string {
  if (rank === null) return text;
  let out = "";
  for (const line of text.split("\n")) {
    if (line === "") continue;
    const parts = line.split("\r").filter((p) => p !== "");
    out += rankPrefix(rank) + (parts[parts.length - 1] ?? "") + "\n";
  }
  return out;
}

/** a view of a feed: what is written, and when it is all written anew */
export type FeedView = { write: (text: string) => void; reset: () => void };

/** Feed: what one choice of output has said, and how it stands. */
export class Feed {
  static MAX = 8 << 20; // characters kept; the oldest go first
  private chunks: string[] = [];
  private size = 0;
  private views = new Set<FeedView>();
  private watchers = new Set<() => void>();
  private stopSource: () => void = () => {};
  private snap: FeedState;
  refs = 0;
  goneTimer: ReturnType<typeof setTimeout> | undefined;

  constructor(readonly key: string) {
    this.snap = { loading: true, error: "", dropped: false, part: null, empty: true, version: 0 };
  }

  /** start: open what feeds it (once); it gives how to close it */
  start(open: (f: Feed) => () => void) {
    this.stopSource = open(this);
  }
  stop() {
    this.stopSource();
    this.stopSource = () => {};
  }

  text(): string {
    return this.chunks.join("");
  }

  write(text: string) {
    if (!text) return;
    this.chunks.push(text);
    this.size += text.length;
    let dropped = false;
    while (this.size > Feed.MAX && this.chunks.length > 1) {
      this.size -= this.chunks.shift()!.length;
      dropped = true;
    }
    for (const v of this.views) v.write(text);
    if (dropped || this.snap.empty) this.set({ dropped: this.snap.dropped || dropped, empty: false });
  }

  /** reset: all it says is text now (asked again from its last lines, an earlier piece put before) */
  reset(text = "", part: FeedState["part"] = this.snap.part) {
    this.chunks = text ? [text] : [];
    this.size = text.length;
    for (const v of this.views) v.reset();
    this.set({ part, empty: !text, dropped: false });
  }

  view(v: FeedView): () => void {
    this.views.add(v);
    return () => this.views.delete(v);
  }

  // how it stands, for the page (useSyncExternalStore)
  set(p: Partial<Omit<FeedState, "version">>) {
    this.snap = { ...this.snap, ...p, version: this.snap.version + 1 };
    for (const w of this.watchers) w();
  }
  state = (): FeedState => this.snap;
  watch = (fn: () => void): (() => void) => {
    this.watchers.add(fn);
    return () => this.watchers.delete(fn);
  };
}

export type FeedState = {
  loading: boolean;
  error: string;
  /** the oldest output was let go (more than Feed.MAX) */
  dropped: boolean;
  /** a kept log of one rank: where the loaded part is in it */
  part: { start: number; size: number } | null;
  empty: boolean;
  version: number;
};

const feeds = new Map<string, Feed>();

/** how long a feed no view shows is kept, its stream open */
export const KEEP_MS = 60_000;

/** acquire: the feed of key — the one kept, or a new one opened by open */
export function acquire(key: string, open: (f: Feed) => () => void): Feed {
  let f = feeds.get(key);
  if (!f) {
    f = new Feed(key);
    feeds.set(key, f);
    f.start(open);
  }
  clearTimeout(f.goneTimer);
  f.refs++;
  return f;
}

/** release: a view lets go; the last one gone, the feed is kept KEEP_MS, then closed */
export function release(f: Feed) {
  f.refs--;
  if (f.refs > 0) return;
  clearTimeout(f.goneTimer);
  f.goneTimer = setTimeout(() => {
    if (f.refs > 0) return;
    f.stop();
    if (feeds.get(f.key) === f) feeds.delete(f.key);
  }, KEEP_MS);
}

/** forget: a feed closed and let go now (it said all it will; asked again, it is opened anew) */
export function forget(f: Feed) {
  clearTimeout(f.goneTimer);
  f.stop();
  if (feeds.get(f.key) === f) feeds.delete(f.key);
}

/** for tests: every feed closed */
export function forgetAll() {
  for (const f of feeds.values()) forget(f);
}
