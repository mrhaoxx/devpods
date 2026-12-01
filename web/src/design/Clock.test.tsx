import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, screen } from "@testing-library/react";
import { Countdown, Elapsed, LimitBar, fmtClockSpan } from "./Clock";
import { fakeSocket, lastWS } from "../test/fakeWS";
import { renderWithProviders } from "../test/render";
import { useTopic } from "../data/ws/hooks";

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-01T00:00:00Z"));
});
afterEach(() => vi.useRealTimers());

describe("fmtClockSpan", () => {
  it.each([
    [0, "0:00"],
    [59, "0:59"],
    [60, "1:00"],
    [3599, "59:59"],
    [3600, "1:00:00"],
    [3725, "1:02:05"],
    [90061, "25:01:01"],
    [-5, "0:00"],
    [12.9, "0:12"],
  ])("%d s → %s", (s, want) => expect(fmtClockSpan(s)).toBe(want));
});

describe("clocks", () => {
  it("Elapsed runs by the second", () => {
    renderWithProviders(<Elapsed since="2026-11-30T23:59:00Z" />);
    expect(screen.getByRole("timer").textContent).toBe("1:00");
    act(() => void vi.advanceTimersByTime(3000));
    expect(screen.getByRole("timer").textContent).toBe("1:03");
  });

  it("Countdown runs down to its end, and says done there", () => {
    renderWithProviders(<Countdown until="2026-12-01T00:00:02Z" done="现在" />);
    expect(screen.getByRole("timer").textContent).toBe("0:02");
    act(() => void vi.advanceTimersByTime(1000));
    expect(screen.getByRole("timer").textContent).toBe("0:01");
    act(() => void vi.advanceTimersByTime(5000));
    expect(screen.getByRole("timer").textContent).toBe("现在");
  });

  it("go by the console's clock, not this machine's", () => {
    function Page() {
      useTopic({ topic: "cluster", params: {}, queryKey: ["x"] }); // something keeps the socket open
      return <Elapsed since="2026-12-01T00:00:00Z" />;
    }
    renderWithProviders(<Page />, { socket: fakeSocket() });
    expect(screen.getByRole("timer").textContent).toBe("0:00");
    act(() => lastWS().open("2026-12-01T00:01:30Z")); // the console is 90 s ahead of this machine
    act(() => void vi.advanceTimersByTime(1000));
    expect(screen.getByRole("timer").textContent).toBe("1:31");
  });

  it("a second passing re-renders the clocks, not what holds them", () => {
    let renders = 0;
    function Table() {
      renders++;
      return (
        <ul>
          {Array.from({ length: 50 }, (_, i) => (
            <li key={i}>
              <Elapsed since="2026-11-30T23:00:00Z" />
            </li>
          ))}
        </ul>
      );
    }
    renderWithProviders(<Table />);
    const before = renders;
    act(() => void vi.advanceTimersByTime(5000));
    expect(renders).toBe(before);
    expect(screen.getAllByRole("timer")[0].textContent).toBe("1:00:05");
  });

  it("LimitBar shows the share of the limit gone, and moves", () => {
    renderWithProviders(<LimitBar since="2026-11-30T23:59:00Z" limitSeconds={240} />);
    const bar = screen.getByRole("progressbar");
    expect(bar.getAttribute("aria-valuenow")).toBe("25");
    act(() => void vi.advanceTimersByTime(60_000));
    expect(bar.getAttribute("aria-valuenow")).toBe("50");
    act(() => void vi.advanceTimersByTime(600_000));
    expect(bar.getAttribute("aria-valuenow")).toBe("100");
  });
});
