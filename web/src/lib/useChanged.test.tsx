import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { useChanged } from "./useChanged";

type Row = { id: string; state: string };
let set: (rows: Row[]) => void = () => {};
let scrolled = 0; // how far the page is scrolled (px), as the rects say

function List({ first }: { first: Row[] }) {
  const [rows, setRows] = useState(first);
  set = setRows;
  const { ref, changed } = useChanged(rows, (r) => r.id, (r) => r.state);
  return (
    <ul ref={ref as React.RefObject<HTMLUListElement>}>
      {rows.map((r) => (
        <li key={r.id} data-key={r.id} data-testid={r.id} className={changed.has(r.id) ? "row-tint" : ""}>
          {r.id}:{r.state}
        </li>
      ))}
    </ul>
  );
}

const rows = (...ids: string[]): Row[] => ids.map((id) => ({ id, state: "Queued" }));
const reduced = (on: boolean) => vi.stubGlobal("matchMedia", (q: string) => ({ matches: on && q.includes("reduce"), addEventListener() {}, removeEventListener() {} }));

beforeEach(() => {
  vi.useFakeTimers();
  reduced(false);
  scrolled = 0;
  // a row's place in the window: 30 px for each row above it, and however far the page is scrolled
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const row = this.hasAttribute("data-key");
    const i = row && this.parentElement ? Array.from(this.parentElement.children).indexOf(this) : 0;
    const top = i * 30 + scrolled;
    return { top, left: 0, bottom: top + 30, right: 100, width: 100, height: 30, x: 0, y: top, toJSON() {} } as DOMRect;
  });
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("useChanged", () => {
  it("marks nothing on the first look", () => {
    render(<List first={rows("a", "b", "c")} />);
    for (const id of ["a", "b", "c"]) {
      expect(screen.getByTestId(id).className).toBe("");
      expect(screen.getByTestId(id).style.transform).toBe("");
    }
  });

  it("a row that changed place starts where it was and slides to where it is", () => {
    render(<List first={rows("a", "b", "c")} />);
    act(() => set(rows("c", "a", "b")));
    expect(screen.getByTestId("c").style.transform).toBe("translateY(60px)"); // it was two rows down
    expect(screen.getByTestId("a").style.transform).toBe("translateY(-30px)");
    act(() => void vi.advanceTimersByTime(50));
    expect(screen.getByTestId("c").style.transform).toBe("");
    expect(screen.getByTestId("c").style.transition).toContain("transform");
    expect(screen.getByTestId("c").className).toBe(""); // moved, not changed
  });

  it("a row whose state changed, or that is new, is tinted for 1.6 s", () => {
    render(<List first={rows("a", "b")} />);
    act(() => set([{ id: "a", state: "Running" }, { id: "b", state: "Queued" }, { id: "n", state: "Queued" }]));
    expect(screen.getByTestId("a").className).toBe("row-tint");
    expect(screen.getByTestId("n").className).toBe("row-tint");
    expect(screen.getByTestId("b").className).toBe("");
    act(() => void vi.advanceTimersByTime(1599));
    expect(screen.getByTestId("a").className).toBe("row-tint");
    act(() => void vi.advanceTimersByTime(2));
    expect(screen.getByTestId("a").className).toBe("");
    expect(screen.getByTestId("n").className).toBe("");
  });

  it("does not move the row under the pointer, nor one with its menu open", () => {
    render(<List first={rows("a", "b", "c")} />);
    fireEvent.mouseEnter(screen.getByTestId("c"));
    const menu = document.createElement("button");
    menu.setAttribute("aria-expanded", "true");
    screen.getByTestId("b").appendChild(menu);
    act(() => set(rows("c", "b", "a")));
    expect(screen.getByTestId("c").style.transform).toBe("");
    expect(screen.getByTestId("b").style.transform).toBe("");
    expect(screen.getByTestId("a").style.transform).toBe("translateY(-60px)");
    fireEvent.mouseLeave(screen.getByTestId("c"));
    act(() => set(rows("a", "b", "c")));
    expect(screen.getByTestId("c").style.transform).toBe("translateY(-60px)");
  });

  it("rows that come into a list that had none (its data arriving) are not all tinted", () => {
    render(<List first={[]} />);
    act(() => set(rows("a", "b", "c")));
    for (const id of ["a", "b", "c"]) expect(screen.getByTestId(id).className).toBe("");
    // from then on, a new one is
    act(() => set(rows("a", "b", "c", "d")));
    expect(screen.getByTestId("d").className).toBe("row-tint");
  });

  it("a second change before the first tint is over leaves nothing tinted for good", () => {
    render(<List first={rows("a", "b")} />);
    act(() => set([{ id: "a", state: "Running" }, { id: "b", state: "Queued" }]));
    act(() => void vi.advanceTimersByTime(800));
    act(() => set([{ id: "a", state: "Running" }, { id: "b", state: "Running" }]));
    expect(screen.getByTestId("a").className).toBe("row-tint");
    expect(screen.getByTestId("b").className).toBe("row-tint");
    act(() => void vi.advanceTimersByTime(801)); // a's 1.6 s are over, b's are not
    expect(screen.getByTestId("a").className).toBe("");
    expect(screen.getByTestId("b").className).toBe("row-tint");
    act(() => void vi.advanceTimersByTime(800));
    expect(screen.getByTestId("b").className).toBe("");
    // and it can be tinted again
    act(() => set([{ id: "a", state: "Done" }, { id: "b", state: "Running" }]));
    expect(screen.getByTestId("a").className).toBe("row-tint");
  });

  it("the page scrolled between two looks slides nothing: a row's place is its place in the list", () => {
    render(<List first={rows("a", "b", "c")} />);
    scrolled = -90; // everything is 90 px further up the window
    act(() => set([{ id: "a", state: "Running" }, { id: "b", state: "Queued" }, { id: "c", state: "Queued" }]));
    for (const id of ["a", "b", "c"]) expect(screen.getByTestId(id).style.transform).toBe("");
  });

  it("a list drawn only once its data is there still keeps the row under the pointer where it is", () => {
    let show: (rows: Row[]) => void = () => {};
    function Late() {
      const [rs, setRs] = useState<Row[]>([]);
      show = setRs;
      const { ref } = useChanged(rs, (r) => r.id, (r) => r.state);
      if (rs.length === 0) return null; // nothing to hang the ref on yet
      return (
        <ul ref={ref as React.RefObject<HTMLUListElement>}>
          {rs.map((r) => (
            <li key={r.id} data-key={r.id} data-testid={r.id}>
              {r.id}
            </li>
          ))}
        </ul>
      );
    }
    render(<Late />);
    act(() => show(rows("a", "b", "c")));
    fireEvent.mouseEnter(screen.getByTestId("c"));
    act(() => show(rows("c", "b", "a")));
    expect(screen.getByTestId("c").style.transform).toBe("");
    expect(screen.getByTestId("a").style.transform).toBe("translateY(-60px)");
  });

  it("with reduced motion asked for, moves and tints nothing", () => {
    reduced(true);
    render(<List first={rows("a", "b")} />);
    act(() => set([{ id: "b", state: "Running" }, { id: "a", state: "Queued" }]));
    expect(screen.getByTestId("b").style.transform).toBe("");
    expect(screen.getByTestId("b").className).toBe("");
    expect(screen.getByTestId("b").textContent).toBe("b:Running"); // the value is there all the same
  });
});
