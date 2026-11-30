import { describe, expect, it } from "vitest";
import { LineBuffer, markSpans } from "./logLines";

const texts = (b: LineBuffer) => b.lines.map((l) => l.text);

describe("LineBuffer", () => {
  it("a newline ends a line; what is open stays the last line and grows", () => {
    const b = new LineBuffer();
    b.push(0, "one\ntw");
    expect(texts(b)).toEqual(["one", "tw"]);
    b.push(0, "o\nthree\n");
    expect(texts(b)).toEqual(["one", "two", "three"]);
  });

  it("a carriage return redraws the line in place; \\r\\n ends it as it stands", () => {
    const b = new LineBuffer();
    b.push(0, "10%\r50%\r100%\ndone\r\nnext");
    expect(texts(b)).toEqual(["100%", "done", "next"]);
    // a bar written as \r + text, an update at a time
    const p = new LineBuffer();
    p.push(0, "start\n\r 1/3");
    p.push(0, "\r 2/3");
    expect(texts(p)).toEqual(["start", " 2/3"]);
    p.push(0, "\r 3/3\n");
    expect(texts(p)).toEqual(["start", " 3/3"]);
  });

  it("colours and styles are spans; other escape sequences are dropped; a style carries over lines", () => {
    const b = new LineBuffer();
    b.push(0, "plain \x1b[31mred \x1b[1;38;5;46mbold green\x1b[0m back\x1b[K\x1b[2A\n");
    const [l] = b.lines;
    expect(l.text).toBe("plain red bold green back");
    expect(l.spans.map((s) => s.text)).toEqual(["plain ", "red ", "bold green", " back"]);
    expect(l.spans[1].fg).toBe("var(--term-1)");
    expect(l.spans[2].bold).toBe(true);
    expect(l.spans[2].fg).toBe("#00ff00");
    expect(l.spans[3].fg).toBeUndefined();
    b.push(0, "\x1b[33mwarn\nstill\x1b[0m\n");
    expect(b.lines[2].spans[0].fg).toBe(b.lines[1].spans[0].fg);
    // true colour, and a title sequence dropped
    b.push(0, "\x1b]0;title\x07\x1b[38;2;1;2;3mx\x1b[m\n");
    expect(b.lines[3].text).toBe("x");
    expect(b.lines[3].spans[0].fg).toBe("rgb(1,2,3)");
  });

  it("the 16 colours are the theme's (light or dark), the 256 and true colours as given", () => {
    const b = new LineBuffer();
    b.push(0, "\x1b[91;44ma\x1b[38;5;9;48;5;0mb\x1b[38;5;46mc\x1b[0m\n");
    expect(b.lines[0].spans.map((s) => [s.text, s.fg, s.bg])).toEqual([
      ["a", "var(--term-9)", "var(--term-4)"],
      ["b", "var(--term-9)", "var(--term-0)"],
      ["c", "#00ff00", "var(--term-0)"],
    ]);
  });

  it("a colour in effect when a line is redrawn carries over the carriage return", () => {
    const b = new LineBuffer();
    b.push(0, "\x1b[32mfoo\rbar\n\x1b[0mplain\n");
    expect(b.lines.map((l) => [l.text, l.spans[0].fg])).toEqual([["bar", "var(--term-2)"], ["plain", undefined]]);
    const e = new LineBuffer();
    e.event(0, "cr", "\x1b[31m 1/2");
    e.event(0, "part", " 2/2");
    expect(e.lines[0].spans[0].fg).toBe("var(--term-1)");
  });

  it("an escape sequence split across chunks is put together", () => {
    const b = new LineBuffer();
    b.push(0, "a\x1b[3");
    b.push(0, "1mb\x1b");
    b.push(0, "[0mc\n");
    expect(texts(b)).toEqual(["abc"]);
    expect(b.lines[0].spans.map((s) => [s.text, s.fg])).toEqual([["a", undefined], ["b", "var(--term-1)"], ["c", undefined]]);
  });

  it("ranks merge in the order their lines come, each with its own open line", () => {
    const b = new LineBuffer();
    b.push(0, "a0\nb0 open");
    b.push(1, "a1\n");
    b.push(0, " more\n");
    expect(b.lines.map((l) => `${l.rank}:${l.text}`)).toEqual(["0:a0", "0:b0 open more", "1:a1"]);
  });

  it("a followed rank's events: a line, a line redrawn, the newline after it, a part", () => {
    const b = new LineBuffer();
    b.event(0, "line", "first");
    b.event(0, "cr", ""); // \r before the bar's text: nothing to show yet
    b.event(0, "part", " 1/2");
    expect(texts(b)).toEqual(["first", " 1/2"]);
    b.event(0, "cr", " 1/2");
    b.event(0, "part", " 2/2");
    expect(texts(b)).toEqual(["first", " 2/2"]);
    b.event(0, "cr", " 2/2");
    b.event(0, "nl", "");
    b.event(0, "line", "after");
    expect(texts(b)).toEqual(["first", " 2/2", "after"]);
  });

  it("holds at most its cap: the oldest lines go, and it says so", () => {
    const b = new LineBuffer(3);
    b.push(0, "1\n2\n3\n4\n5\n");
    expect(texts(b)).toEqual(["3", "4", "5"]);
    expect(b.dropped).toBe(2);
  });

  it("a rank's lines go when its stream begins again; the others' stay", () => {
    const b = new LineBuffer();
    b.push(0, "a\nopen");
    b.push(1, "b\n");
    b.clearRank(0);
    expect(b.lines.map((l) => `${l.rank}:${l.text}`)).toEqual(["1:b"]);
    b.push(0, "anew\n");
    expect(b.lines.map((l) => `${l.rank}:${l.text}`)).toEqual(["1:b", "0:anew"]);
  });

  it("tput sgr0's character-set sequence leaves nothing on the line", () => {
    const b = new LineBuffer();
    b.push(0, "\x1b[1mbold\x1b(B\x1b[m plain\n");
    expect(b.lines[0].text).toBe("bold plain");
  });

  it("an earlier piece is put before what is there", () => {
    const b = new LineBuffer();
    b.push(0, "c\nd\n");
    b.prepend(0, "a\nb\n");
    expect(texts(b)).toEqual(["a", "b", "c", "d"]);
  });
});

describe("markSpans", () => {
  it("marks what was searched for, whatever the case, across spans", () => {
    const b = new LineBuffer();
    b.push(0, "step \x1b[32mLoss\x1b[0m loss\n");
    const marked = markSpans(b.lines[0].spans, "loss");
    expect(marked.map((s) => [s.text, !!s.hit])).toEqual([["step ", false], ["Loss", true], [" ", false], ["loss", true]]);
    expect(markSpans(b.lines[0].spans, "")).toBe(b.lines[0].spans);
  });
});
