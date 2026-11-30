// Tailwind keeps an @theme variable in the built CSS only when the source
// names it literally; a colour read as var(--owner-${n}) or from an ANSI
// code is never named so, and would vanish from the light theme. Such
// colours live in a plain :root rule instead.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const css = readFileSync(new URL("../index.css", import.meta.url), "utf8"); // a ?raw import of CSS is empty under vitest

describe("theme", () => {
  it("colours named only at run time are not @theme variables (they would be pruned)", () => {
    expect(css.length).toBeGreaterThan(1000);
    const start = css.indexOf("@theme {");
    const theme = css.slice(start, css.indexOf("\n}\n", start));
    expect(theme.match(/--(owner|term)-[\w-]+:/g) ?? []).toEqual([]);
    for (const v of ["--owner-0", "--owner-9", "--term-3", "--term-15", "--term-current"]) expect(css).toMatch(new RegExp(`:root[^{]*\\{[^}]*${v}:`));
  });

  it("people's colours are none of the status colours, and no two alike", () => {
    // the light set: the first of each name in the file (@theme, then the plain :root); the dark: from its block on
    const sets = [css, css.slice(css.indexOf(':root[data-theme="dark"]'))];
    const val = (block: string, name: string) => new RegExp(`${name}:\\s*(#[0-9a-f]{6})`).exec(block)?.[1];
    const rgb = (h: string) => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
    const far = (a: string, b: string) => Math.hypot(...rgb(a).map((x, i) => x - rgb(b)[i])) >= 48;
    const status = (block: string) => ["--color-accent", "--color-fail", "--color-warm", "--color-run"].map((n) => val(block, n)!);
    for (const block of sets) {
      const owners = Array.from({ length: 10 }, (_, i) => val(block, `--owner-${i}`)!);
      expect(owners.every(Boolean)).toBe(true);
      for (const o of owners) for (const st of status(block)) expect(far(o, st), `${o} near ${st}`).toBe(true);
      owners.forEach((a, i) => owners.slice(i + 1).forEach((b) => expect(far(a, b), `${a} near ${b}`).toBe(true)));
    }
  });
});
