import { afterEach, describe, expect, it, vi } from "vitest";
import { act, screen } from "@testing-library/react";
import { LiveMark } from "./LiveMark";
import { fakeSocket, lastWS } from "../test/fakeWS";
import { renderWithProviders } from "../test/render";
import { useTopic } from "../data/ws/hooks";

function Page() {
  const { fed } = useTopic({ topic: "cluster", params: {}, queryKey: ["cluster-state"] });
  return (
    <div data-testid="bar">
      <LiveMark fed={fed} />
    </div>
  );
}

describe("LiveMark", () => {
  afterEach(() => vi.useRealTimers());

  it("says nothing where there is no socket", () => {
    renderWithProviders(<Page />);
    expect(screen.getByTestId("bar").textContent).toBe("");
  });

  it("says 连接中… until the page's topic has answered, then 实时", () => {
    renderWithProviders(<Page />, { socket: fakeSocket() });
    expect(screen.getByTestId("bar").textContent).toBe("连接中…");
    act(() => lastWS().open());
    expect(screen.getByTestId("bar").textContent).toBe("连接中…");
    act(() => lastWS().answer("cluster", { items: [] }));
    expect(screen.getByTestId("bar").textContent).toBe("实时");
    expect(screen.getByRole("status").getAttribute("data-live")).toBe("live");
  });

  it("away, says so with the age of what is shown, counting up", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-01T00:00:00Z"));
    renderWithProviders(<Page />, { socket: fakeSocket() });
    act(() => lastWS().open());
    act(() => lastWS().answer("cluster", { items: [] }));
    act(() => lastWS().drop());
    act(() => void vi.advanceTimersByTime(12_000));
    expect(screen.getByTestId("bar").textContent).toBe("重连中 · 0:12 前的数据");
    expect(screen.getByRole("status").getAttribute("data-live")).toBe("away");
    act(() => void vi.advanceTimersByTime(60_000));
    expect(screen.getByTestId("bar").textContent).toBe("重连中 · 1:12 前的数据");
  });
});
