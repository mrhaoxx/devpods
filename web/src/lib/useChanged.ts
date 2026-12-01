// What changed, shown as a change (design 2026-12-01): a list given anew
// is compared with what it was — a row whose place changed starts where it
// was and slides to where it is; a row that is new, or whose fingerprint
// changed, is tinted for a moment. Nothing on the first look, nor when a
// list that had no rows gets its first (its data arriving); nothing at all
// where reduced motion is asked for; and a row under the pointer, or with
// its menu open, is not moved from under it.
import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";

const SLIDE_MS = 550;
const TINT_MS = 1600;

const still = () => typeof window !== "undefined" && !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;

/** useChanged: `ref` goes on the rows' container, whose row elements carry
 *  data-key={key(row)}; `changed` holds the keys to tint now. */
export function useChanged<T>(rows: T[], key: (r: T) => string, print: (r: T) => string): { ref: RefObject<HTMLElement>; changed: ReadonlySet<string> } {
  const ref = useRef<HTMLElement>(null);
  const tops = useRef<Map<string, number> | null>(null);
  const prints = useRef<Map<string, string> | null>(null);
  const hovered = useRef<Element | null>(null);
  const listening = useRef<HTMLElement | null>(null);
  const timers = useRef(new Map<string, ReturnType<typeof setTimeout>>());
  const [changed, setChanged] = useState<ReadonlySet<string>>(new Set());

  // the row under the pointer — listened for on the container whenever it
  // is there (a list may be drawn only once its data has come)
  const unlisten = useRef<(() => void) | null>(null);
  useLayoutEffect(() => {
    const box = ref.current;
    if (box === listening.current) return;
    unlisten.current?.();
    unlisten.current = null;
    listening.current = box;
    hovered.current = null;
    if (!box) return;
    const over = (e: Event) => {
      hovered.current = (e.target as Element).closest?.("[data-key]") ?? null;
    };
    const out = (e: MouseEvent) => {
      hovered.current = (e.relatedTarget as Element | null)?.closest?.("[data-key]") ?? null;
    };
    box.addEventListener("mouseover", over);
    box.addEventListener("mouseout", out);
    unlisten.current = () => {
      box.removeEventListener("mouseover", over);
      box.removeEventListener("mouseout", out);
    };
  });
  useEffect(() => {
    const pending = timers.current;
    return () => {
      unlisten.current?.();
      for (const t of pending.values()) clearTimeout(t);
    };
  }, []);

  const sig = rows.map((r) => `${key(r)}\u0000${print(r)}`).join("\u0001");

  // which rows are new or changed, against the look before: each tinted
  // for TINT_MS from its own change
  useEffect(() => {
    const now = new Map(rows.map((r) => [key(r), print(r)]));
    const was = prints.current;
    prints.current = now;
    if (!was || was.size === 0 || still()) return;
    const fresh = [...now].filter(([k, p]) => was.get(k) !== p).map(([k]) => k);
    if (fresh.length === 0) return;
    setChanged((c) => new Set([...c, ...fresh]));
    for (const k of fresh) {
      clearTimeout(timers.current.get(k));
      timers.current.set(
        k,
        setTimeout(() => {
          timers.current.delete(k);
          setChanged((c) => new Set([...c].filter((x) => x !== k)));
        }, TINT_MS),
      );
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sig]);

  // where each row is in the list, against where it was: those that moved
  // slide. A row's place is measured from the container's top, so the page
  // scrolled (or something drawn above the list) moves nothing.
  useLayoutEffect(() => {
    const box = ref.current;
    if (!box) {
      tops.current = null;
      return;
    }
    const els = [...box.querySelectorAll<HTMLElement>("[data-key]")];
    for (const el of els) {
      // measured where it lies, not where a slide under way has it
      el.style.transition = "none";
      el.style.transform = "";
    }
    const origin = box.getBoundingClientRect().top;
    const now = new Map<string, number>();
    for (const el of els) now.set(el.dataset.key!, el.getBoundingClientRect().top - origin);
    const was = tops.current;
    tops.current = now;
    if (!was || still()) return;
    const moved: HTMLElement[] = [];
    for (const el of els) {
      const before = was.get(el.dataset.key!);
      const by = before === undefined ? 0 : before - now.get(el.dataset.key!)!;
      if (Math.abs(by) < 1 || el === hovered.current || el.querySelector('[aria-expanded="true"]')) continue;
      el.style.transform = `translateY(${by}px)`;
      moved.push(el);
    }
    if (moved.length === 0) return;
    void box.offsetHeight; // the browser takes in where they start from
    const frame = requestAnimationFrame(() => {
      for (const el of moved) {
        el.style.transition = `transform ${SLIDE_MS}ms cubic-bezier(0.2, 0.8, 0.2, 1)`;
        el.style.transform = "";
      }
    });
    return () => cancelAnimationFrame(frame);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sig]);

  return { ref, changed };
}
