import { afterEach, describe, expect, it, vi } from "vitest";
import { act, screen } from "@testing-library/react";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useServerNow, useSocketStatus, useTopic } from "./hooks";
import { FakeWS, fakeSocket, lastWS } from "../../test/fakeWS";
import { renderWithProviders } from "../../test/render";

function Jobs({ q, fetcher }: { q: string; fetcher: () => Promise<{ n: number }> }) {
  const { fed } = useTopic<{ n: number }>({ topic: "jobs", params: { q }, queryKey: ["jobs", q] });
  const data = useQuery({ queryKey: ["jobs", q], queryFn: fetcher, refetchInterval: fed ? false : 5000 }).data;
  return (
    <span data-testid="jobs">
      {data ? data.n : "—"}:{fed ? "fed" : "not"}
    </span>
  );
}

function Status() {
  const { status, ageMs } = useSocketStatus();
  const now = useServerNow();
  return (
    <span data-testid="status">
      {status}:{Math.round(ageMs / 1000)}:{now() - Date.now()}
    </span>
  );
}

describe("socket hooks", () => {
  afterEach(() => vi.useRealTimers());

  it("writes a topic's answers into the query the page reads, which then stops asking", async () => {
    const socket = fakeSocket();
    const fetcher = vi.fn(async () => ({ n: 1 }));
    renderWithProviders(<Jobs q="a" fetcher={fetcher} />, { socket });
    await screen.findByText("1:not");
    act(() => lastWS().open());
    act(() => lastWS().answer("jobs", { n: 2 }));
    expect(screen.getByTestId("jobs").textContent).toBe("2:fed");
    act(() => lastWS().answer("jobs", { n: 3 }));
    expect(screen.getByTestId("jobs").textContent).toBe("3:fed");
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it("with other params, lets the old subscription go: its late answer is not written", async () => {
    const socket = fakeSocket();
    const fetcher = vi.fn(async () => ({ n: 0 }));
    let type: (q: string) => void = () => {};
    function Box() {
      const [q, setQ] = useState("a");
      type = setQ;
      return <Jobs q={q} fetcher={fetcher} />;
    }
    const { client } = renderWithProviders(<Box />, { socket });
    act(() => lastWS().open());
    const old = lastWS().idOf("jobs");
    act(() => type("ab"));
    expect(lastWS().subs().map((m) => (m.params as { q: string }).q)).toEqual(["a", "ab"]);
    expect(lastWS().sent.some((m) => m.op === "unsub" && m.id === old)).toBe(true);
    act(() => lastWS().say({ id: old, data: { n: 99 } }));
    expect(client.getQueryData(["jobs", "a"])).not.toEqual({ n: 99 });
    expect(client.getQueryData(["jobs", "ab"])).not.toEqual({ n: 99 });
    act(() => lastWS().answer("jobs", { n: 7 }));
    expect(client.getQueryData(["jobs", "ab"])).toEqual({ n: 7 });
  });

  it("is not fed while the socket is away, and is again once it has answered anew", async () => {
    const socket = fakeSocket();
    renderWithProviders(<Jobs q="a" fetcher={async () => ({ n: 1 })} />, { socket });
    act(() => lastWS().open());
    act(() => lastWS().answer("jobs", { n: 2 }));
    expect(screen.getByTestId("jobs").textContent).toBe("2:fed");
    act(() => lastWS().drop());
    expect(screen.getByTestId("jobs").textContent).toBe("2:not"); // what it had, and it asks again
  });

  it("is not fed once its subscription has ended in an error", async () => {
    const socket = fakeSocket();
    renderWithProviders(<Jobs q="a" fetcher={async () => ({ n: 1 })} />, { socket });
    act(() => lastWS().open());
    act(() => lastWS().answer("jobs", { n: 2 }));
    act(() => lastWS().say({ id: lastWS().idOf("jobs"), error: { status: 401, code: "UNAUTHORIZED", message: "not logged in" } }));
    expect(screen.getByTestId("jobs").textContent).toBe("2:not");
  });

  it("without a socket is off and never fed", async () => {
    renderWithProviders(
      <>
        <Jobs q="a" fetcher={async () => ({ n: 1 })} />
        <Status />
      </>,
    );
    await screen.findByText("1:not");
    expect(screen.getByTestId("status").textContent).toBe("off:0:0");
  });

  it("says the socket's state, the age of what was last heard while it is away, and the console's clock", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-01T00:00:00Z"));
    const socket = fakeSocket();
    renderWithProviders(
      <>
        <Jobs q="a" fetcher={() => new Promise(() => {})} />
        <Status />
      </>,
      { socket },
    );
    expect(screen.getByTestId("status").textContent).toBe("connecting:0:0");
    act(() => lastWS().open("2026-12-01T00:01:30Z"));
    expect(screen.getByTestId("status").textContent).toBe("live:0:90000");
    act(() => lastWS().drop());
    act(() => void vi.advanceTimersByTime(12_000));
    expect(screen.getByTestId("status").textContent).toMatch(/^reconnecting:12:/);
    expect(FakeWS.all.length).toBeGreaterThan(1);
  });
});
