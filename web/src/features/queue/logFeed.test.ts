import { afterEach, describe, expect, it, vi } from "vitest";
import { AllText, Feed, KEEP_MS, RankText, acquire, forgetAll, keptText, rankPrefix, release } from "./logFeed";

const ERASE = "\x1b[K";

describe("RankText", () => {
  it("a line ends with a newline", () => {
    const t = new RankText();
    expect(t.event("line", "epoch 1") + t.event("line", "epoch 2")).toBe("epoch 1\nepoch 2\n");
  });

  it("a line drawn again goes back to its start, and what it leaves of a longer one is erased", () => {
    const t = new RankText();
    expect(t.event("cr", "progress 100%")).toBe("progress 100%\r");
    expect(t.event("cr", " 5%")).toBe(` 5%${ERASE}\r`);
    expect(t.event("nl", "")).toBe("\n");
    expect(t.event("line", "next")).toBe("next\n"); // a new line erases nothing
  });

  it("a part is written as far as it has grown, once", () => {
    const t = new RankText();
    expect(t.event("part", "Password: ")).toBe("Password: ");
    expect(t.event("part", "Password: ***")).toBe("***");
    expect(t.event("line", "Password: *** ok")).toBe(" ok\n");
  });

  it("a part that is not what was written of the line draws it anew", () => {
    const t = new RankText();
    t.event("part", "abc");
    expect(t.event("part", "xyz")).toBe("\rxyz");
  });

  it("a part after a line drawn again erases what is left of it", () => {
    const t = new RankText();
    t.event("cr", "downloading 50%");
    expect(t.event("part", "ok")).toBe(`ok${ERASE}`);
    expect(t.event("part", "ok!")).toBe("!");
  });
});

describe("AllText", () => {
  it("each line after its rank; one drawn again shown as it stands when it ends; one not ended not at all", () => {
    const t = new AllText();
    let out = t.event(0, "line", "zero");
    out += t.event(1, "cr", " 10%") + t.event(1, "part", " 50%") + t.event(1, "cr", " 90%");
    expect(out).toBe(rankPrefix(0) + "zero\n");
    expect(t.event(1, "nl", "")).toBe(rankPrefix(1) + " 90%\n");
    expect(t.event(1, "nl", "")).toBe(""); // nothing returned to: nothing to end
  });

  it("the ranks' colours are the terminal's own (SGR), so the theme's", () => {
    expect(rankPrefix(0)).toMatch(/^\x1b\[\d+m0│\x1b\[0m $/);
    expect(rankPrefix(9)).toMatch(/^\x1b\[\d+m9│/);
  });
});

describe("keptText", () => {
  it("one rank's kept log as it is; all ranks: each line after its rank, a line drawn again as it ended", () => {
    expect(keptText("a\r\nb\n", null)).toBe("a\r\nb\n");
    expect(keptText("x 10%\rx 100%\ndone\n", 2)).toBe(rankPrefix(2) + "x 100%\n" + rankPrefix(2) + "done\n");
  });
});

describe("Feed", () => {
  it("what it says reaches its views; all of it is in its text; said anew, its views are reset", () => {
    const f = new Feed("k");
    const got: string[] = [];
    const off = f.view({ write: (s) => got.push(s), reset: () => got.push("<reset>") });
    expect(f.state().empty).toBe(true);
    f.write("a\n");
    f.write("b\n");
    expect(f.text()).toBe("a\nb\n");
    expect(f.state().empty).toBe(false);
    f.reset("c\n");
    expect(got).toEqual(["a\n", "b\n", "<reset>"]);
    expect(f.text()).toBe("c\n");
    off();
    f.write("d\n");
    expect(got).toHaveLength(3);
  });

  it("past its size the oldest output goes, and it says so", () => {
    const was = Feed.MAX;
    Feed.MAX = 10;
    try {
      const f = new Feed("k");
      f.write("12345\n");
      f.write("67890\n");
      expect(f.text()).toBe("67890\n");
      expect(f.state().dropped).toBe(true);
    } finally {
      Feed.MAX = was;
    }
  });
});

describe("acquire / release", () => {
  afterEach(() => {
    forgetAll();
    vi.useRealTimers();
  });

  it("a feed shown again is the one kept — opened once — until no view has shown it for KEEP_MS", () => {
    vi.useFakeTimers();
    const stop = vi.fn();
    const open = vi.fn(() => stop);
    const a = acquire("job/0", open);
    a.write("kept\n");
    release(a);
    vi.advanceTimersByTime(KEEP_MS - 1);
    const b = acquire("job/0", open);
    expect(b).toBe(a);
    expect(b.text()).toBe("kept\n");
    expect(open).toHaveBeenCalledTimes(1);
    release(b);
    vi.advanceTimersByTime(KEEP_MS);
    expect(stop).toHaveBeenCalledTimes(1);
    const c = acquire("job/0", open);
    expect(c).not.toBe(a);
    expect(open).toHaveBeenCalledTimes(2);
  });

  it("each choice has its own feed", () => {
    const a = acquire("job/0", () => () => {});
    const b = acquire("job/all", () => () => {});
    expect(a).not.toBe(b);
  });
});
