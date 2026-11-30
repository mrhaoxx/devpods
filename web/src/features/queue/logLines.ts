// A rank's output as lines (design 2026-11-29): a newline ends a line, a
// carriage return redraws it in place (a progress bar stays one line),
// SGR codes colour and style its text, any other escape sequence is
// dropped. Several ranks' lines merge in the order they come.

export type Span = { text: string; fg?: string; bg?: string; bold?: boolean; dim?: boolean; italic?: boolean; underline?: boolean; hit?: boolean };
export type Line = { id: number; rank: number; text: string; spans: Span[] };
export type LineEvent = "line" | "cr" | "nl" | "part";

type Style = Omit<Span, "text" | "hit">;

// the 16 colours on a dark terminal (GitHub dark's)
// the 16 colours are the theme's (index.css --term-0…15): readable on a light page and a dark one
const BASE = Array.from({ length: 8 }, (_, i) => `var(--term-${i})`);
const BRIGHT = Array.from({ length: 8 }, (_, i) => `var(--term-${i + 8})`);
const hex = (n: number) => n.toString(16).padStart(2, "0");
function colour256(n: number): string {
  if (n < 8) return BASE[n];
  if (n < 16) return BRIGHT[n - 8];
  if (n >= 232) {
    const v = 8 + (n - 232) * 10;
    return `#${hex(v)}${hex(v)}${hex(v)}`;
  }
  const c = n - 16;
  const level = (x: number) => (x === 0 ? 0 : 55 + x * 40);
  return `#${hex(level(Math.floor(c / 36)))}${hex(level(Math.floor(c / 6) % 6))}${hex(level(c % 6))}`;
}

/** sgr applies the codes of one ESC[…m to a style. */
function sgr(codes: number[], s: Style): Style {
  let out = { ...s };
  for (let i = 0; i < codes.length; i++) {
    const c = codes[i];
    if (c === 0) out = {};
    else if (c === 1) out.bold = true;
    else if (c === 2) out.dim = true;
    else if (c === 3) out.italic = true;
    else if (c === 4) out.underline = true;
    else if (c === 22) {
      delete out.bold;
      delete out.dim;
    } else if (c === 23) delete out.italic;
    else if (c === 24) delete out.underline;
    else if (c >= 30 && c <= 37) out.fg = BASE[c - 30];
    else if (c >= 90 && c <= 97) out.fg = BRIGHT[c - 90];
    else if (c === 39) delete out.fg;
    else if (c >= 40 && c <= 47) out.bg = BASE[c - 40];
    else if (c >= 100 && c <= 107) out.bg = BRIGHT[c - 100];
    else if (c === 49) delete out.bg;
    else if (c === 38 || c === 48) {
      const key = c === 38 ? "fg" : "bg";
      if (codes[i + 1] === 5 && codes[i + 2] !== undefined) {
        out[key] = colour256(codes[i + 2]);
        i += 2;
      } else if (codes[i + 1] === 2 && codes[i + 4] !== undefined) {
        out[key] = `rgb(${codes[i + 2]},${codes[i + 3]},${codes[i + 4]})`;
        i += 4;
      }
    }
  }
  return out;
}

const sameStyle = (a: Style, b: Style) => a.fg === b.fg && a.bg === b.bg && !!a.bold === !!b.bold && !!a.dim === !!b.dim && !!a.italic === !!b.italic && !!a.underline === !!b.underline;

/** render: raw (one line's text, escape sequences in it) as spans, from style on; the style it ends in. */
function render(raw: string, style: Style): { spans: Span[]; text: string; style: Style } {
  const spans: Span[] = [];
  let text = "";
  let cur = style;
  let run = "";
  const flush = () => {
    if (!run) return;
    const last = spans[spans.length - 1];
    if (last && sameStyle(last, cur)) last.text += run;
    else spans.push({ text: run, ...cur });
    text += run;
    run = "";
  };
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (ch !== "\x1b") {
      // other control characters (but tab) are not text
      if (ch >= " " || ch === "\t") run += ch;
      continue;
    }
    const next = raw[i + 1];
    if (next === "[") {
      // CSI: parameters, then a final byte @–~
      let j = i + 2;
      while (j < raw.length && (raw.charCodeAt(j) < 0x40 || raw.charCodeAt(j) > 0x7e)) j++;
      if (j < raw.length && raw[j] === "m") {
        flush();
        const body = raw.slice(i + 2, j);
        cur = sgr(body === "" ? [0] : body.split(";").map((x) => Number(x) || 0), cur);
      }
      i = j;
    } else if (next === "]") {
      // OSC: to BEL or ESC \
      let j = i + 2;
      while (j < raw.length && raw[j] !== "\x07" && !(raw[j] === "\x1b" && raw[j + 1] === "\\")) j++;
      i = raw[j] === "\x1b" ? j + 1 : j;
    } else if (next === "(" || next === ")") i += 2; // a character set chosen (tput sgr0's ESC ( B)
    else i++; // a two-byte escape
  }
  flush();
  return { spans, text, style: cur };
}

/** incompleteEscape: where an escape sequence cut off by the chunk's end begins in s (-1: none). */
function incompleteEscape(s: string): number {
  const i = s.lastIndexOf("\x1b");
  if (i < 0) return -1;
  const rest = s.slice(i + 1);
  if (rest === "") return i;
  if (rest[0] === "[") return /[\x40-\x7e]/.test(rest.slice(1)) ? -1 : i;
  if (rest[0] === "]") return rest.includes("\x07") || rest.includes("\x1b\\") ? -1 : i;
  return -1;
}

type Open = {
  line?: Line; // its open line, in lines
  style: Style; // at that line's start
  mid?: Style; // at the last carriage return on it: what is drawn over the line starts so
  raw: string; // push: the text since the last line end or carriage return
  afterCR: boolean; // push: the last byte was a carriage return
};

/** LineBuffer: ranks' output as lines, at most cap of them (the oldest go). */
export class LineBuffer {
  lines: Line[] = [];
  /** how many lines went for the cap */
  dropped = 0;
  /** grows with every change */
  version = 0;
  private open = new Map<number, Open>();
  private nextId = 1;
  constructor(private cap = 50_000) {}

  private of(rank: number): Open {
    let o = this.open.get(rank);
    if (!o) {
      o = { style: {}, raw: "", afterCR: false };
      this.open.set(rank, o);
    }
    return o;
  }

  /** set the rank's open line to raw (making one if it has none). */
  private setOpen(rank: number, o: Open, raw: string): Style {
    const r = render(raw, o.mid ?? o.style);
    if (o.line) {
      const i = this.lines.lastIndexOf(o.line);
      o.line = { ...o.line, text: r.text, spans: r.spans };
      if (i >= 0) this.lines[i] = o.line;
      else this.lines.push(o.line);
    } else {
      o.line = { id: this.nextId++, rank, text: r.text, spans: r.spans };
      this.lines.push(o.line);
    }
    return r.style;
  }

  /** event: what a followed rank's stream says — a line ended (line), one
   *  redrawn (cr: what comes next overwrites it), the newline after such a
   *  return (nl), or how far an open line goes (part). */
  event(rank: number, kind: LineEvent, data: string) {
    const o = this.of(rank);
    switch (kind) {
      case "line":
        o.style = this.setOpen(rank, o, data);
        o.line = o.mid = undefined;
        break;
      case "nl":
        if (!o.line) this.setOpen(rank, o, "");
        if (o.mid) o.style = o.mid;
        o.line = o.mid = undefined;
        break;
      case "cr":
        // a return before any text of the redrawn line: what is shown stays
        if (data !== "" || !o.line) o.mid = this.setOpen(rank, o, data);
        break;
      case "part":
        this.setOpen(rank, o, data);
        break;
    }
    this.trim();
    this.version++;
  }

  /** push: raw output of rank as it comes (a kept log's piece). */
  push(rank: number, chunk: string) {
    const o = this.of(rank);
    let raw = o.raw;
    let style = o.style;
    const end = (text: string) => {
      style = this.setOpen(rank, o, text);
      o.style = style;
      o.line = o.mid = undefined;
    };
    for (let i = 0; i < chunk.length; i++) {
      const ch = chunk[i];
      if (ch === "\n") {
        if (o.afterCR) {
          if (!o.line) this.setOpen(rank, o, "");
          if (o.mid) o.style = o.mid;
          o.line = o.mid = undefined;
        } else end(raw);
        raw = "";
        o.afterCR = false;
      } else if (ch === "\r") {
        if (raw !== "" || !o.line) o.mid = this.setOpen(rank, o, raw);
        raw = "";
        o.afterCR = true;
      } else {
        raw += ch;
        o.afterCR = false;
      }
    }
    o.raw = raw;
    // what is open shows as far as it goes (but an escape sequence cut off)
    if (raw !== "") {
      const cut = incompleteEscape(raw);
      this.setOpen(rank, o, cut < 0 ? raw : raw.slice(0, cut));
    }
    this.trim();
    this.version++;
  }

  /** prepend: an earlier piece of rank's output (whole lines), before what is there. */
  prepend(rank: number, piece: string) {
    const b = new LineBuffer(this.cap);
    b.nextId = -1_000_000_000 + this.version * 100_000; // ids of their own
    b.push(rank, piece);
    const older = b.lines.map((l, i) => ({ ...l, id: -(this.nextId + i) }));
    this.nextId += older.length;
    this.lines = [...older, ...this.lines];
    this.version++;
  }

  /** clearRank: rank's lines go (its stream begins again: what it says is said anew). */
  clearRank(rank: number) {
    this.lines = this.lines.filter((l) => l.rank !== rank);
    this.open.delete(rank);
    this.version++;
  }

  clear() {
    this.lines = [];
    this.open.clear();
    this.dropped = 0;
    this.version++;
  }

  private trim() {
    const over = this.lines.length - this.cap;
    if (over > 0) {
      this.lines.splice(0, over);
      this.dropped += over;
    }
  }
}

/** markSpans: spans with every occurrence of query (whatever the case) in spans of its own, marked. */
export function markSpans(spans: Span[], query: string): Span[] {
  if (!query) return spans;
  const q = query.toLowerCase();
  const text = spans.map((s) => s.text).join("");
  const lower = text.toLowerCase();
  const hits: [number, number][] = [];
  for (let i = lower.indexOf(q); i >= 0; i = lower.indexOf(q, i + q.length)) hits.push([i, i + q.length]);
  if (hits.length === 0) return spans;
  const out: Span[] = [];
  let pos = 0;
  for (const s of spans) {
    const end = pos + s.text.length;
    let at = pos;
    for (const [a, b] of hits) {
      if (b <= at || a >= end) continue;
      if (a > at) out.push({ ...s, text: text.slice(at, a) });
      out.push({ ...s, text: text.slice(Math.max(a, at), Math.min(b, end)), hit: true });
      at = Math.min(b, end);
    }
    if (at < end) out.push({ ...s, text: text.slice(at, end) });
    pos = end;
  }
  return out;
}
