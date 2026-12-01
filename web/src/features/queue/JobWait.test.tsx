import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, within } from "@testing-library/react";
import type { Job } from "../../data/api";
import { JobWait } from "./JobWait";
import { renderWithProviders, stubFetch } from "../../test/render";

const at = "2026-11-30T04:00:00Z";
const plus = (h: number) => new Date(Date.parse(at) + h * 3_600_000).toISOString();
const job = { id: "co4dj", owner: "u", phase: "Queued", nodes: 0, tasks: 3, gpus: 8, cpus: 127, timeLimitSeconds: 86400, priority: 0, mine: true, canManage: true, submitted: at } as Job;

// eight B300 machines, none free: room in 1–7 h, the last never
const b300 = (roomAt: boolean) =>
  [5, 6, 7, 8, 9, 10, 11, 12].map((n, i) => ({
    name: `st${n}`, model: "NVIDIA-B300-SXM6-AC", gpu: 0, gpuTotal: 8, cpu: 40, cpuTotal: 192,
    ...(roomAt && i < 7 ? { roomAt: plus(i + 1) } : {}),
    holders: [{ what: "job", id: `j${n}`, owner: "bob", until: plus(i + 1) }],
  }));
const cpus = (picked: number) =>
  Array.from({ length: 12 }, (_, i) => ({ name: `c${i}`, gpu: 0, gpuTotal: 0, cpu: i % 3 === 0 ? 0 : 64, cpuTotal: 64, ...(i === picked ? { picks: 1 } : {}) }));

const placing = {
  at, position: 1, expectedStart: plus(2), reason: "capacity", placing: true,
  groups: [{
    clusters: ["st"],
    parts: [
      { role: "prefill", replicas: 1, gpus: 8, cpus: 127, fits: false, machines: b300(true) },
      { role: "decode", replicas: 1, gpus: 8, cpus: 127, fits: false, machines: b300(true) },
      { role: "router", replicas: 1, gpus: 0, cpus: 8, fits: true, machines: cpus(1) },
    ],
  }],
};

describe("JobWait", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("the job being placed: each role's machines, ✓ or ✗, where it would go, and when the machines it waits for have room", async () => {
    stubFetch({ "/api/jobs/co4dj/wait": placing });
    renderWithProviders(<JobWait job={job} />);
    const roles = await screen.findByRole("list", { name: "角色" });
    const rows = within(roles).getAllByRole("listitem", { name: /^(prefill|decode|router)$/ });
    expect(rows.map((r) => r.getAttribute("aria-label"))).toEqual(["prefill", "decode", "router"]);
    expect(rows[0].textContent).toContain("8 卡");
    expect(rows[0].textContent).toContain("B300");
    expect(rows[0].textContent).toContain("✗");
    expect(rows[2].textContent).toContain("8 核");
    expect(rows[2].textContent).toContain("✓");
    const picked = within(within(rows[2]).getByRole("list")).getAllByRole("listitem").filter((li) => li.getAttribute("aria-current"));
    expect(picked.map((li) => li.getAttribute("title")?.split(" ")[0])).toEqual(["c1"]);
    // one timeline: prefill and decode wait for the same machines
    const lines = screen.getAllByRole("group", { name: /什么时候有位置$/ });
    expect(lines).toHaveLength(1);
    const bars = within(lines[0]).getAllByRole("listitem").map((li) => li.getAttribute("aria-label"));
    expect(bars).toEqual(["st5", "st6", "st7", "st8", "+4"]);
    expect(within(lines[0]).getByRole("img", { name: /^预计开始 \d\d:\d\d:\d\d$/ })).toBeTruthy();
  });

  it("parts of the job share a machine: one that does not fit still waits for the machine another part would take", async () => {
    const one = (picks: number, roomAt?: string) => [{ name: "orbstack", gpu: 0, gpuTotal: 0, cpu: 5.5, cpuTotal: 18, ...(picks ? { picks } : {}), ...(roomAt ? { roomAt } : {}) }];
    stubFetch({
      "/api/jobs/co4dj/wait": {
        ...placing,
        groups: [{ clusters: [""], parts: [
          { role: "big", replicas: 1, gpus: 0, cpus: 10, fits: false, machines: one(0, plus(1)) },
          { role: "small", replicas: 1, gpus: 0, cpus: 1, fits: true, machines: one(1) },
        ] }],
      },
    });
    renderWithProviders(<JobWait job={job} />);
    const line = await screen.findByRole("group", { name: /什么时候有位置$/ });
    expect(within(line).getAllByRole("listitem").map((li) => li.getAttribute("aria-label"))).toEqual(["orbstack"]);
  });

  it("a job no longer waiting (409): nothing", async () => {
    const calls = stubFetch({ "/api/jobs/co4dj/wait": () => new Response(JSON.stringify({ code: "NOT_WAITING", message: "this job is not waiting in line" }), { status: 409, headers: { "Content-Type": "application/json" } }) });
    renderWithProviders(<JobWait job={job} />);
    await vi.waitFor(() => expect(calls.some((c) => c.url.pathname.endsWith("/wait"))).toBe(true));
    expect(screen.queryByRole("region", { name: "排队情况" })).toBeNull();
    expect(screen.queryByRole("list", { name: "角色" })).toBeNull();
  });

  it("a job not being placed: its machines' squares only", async () => {
    stubFetch({ "/api/jobs/co4dj/wait": { ...placing, placing: false, reason: "behind", groups: [{ clusters: ["st"], parts: [{ role: "prefill", replicas: 1, gpus: 8, cpus: 127, machines: b300(false) }] }] } });
    renderWithProviders(<JobWait job={job} />);
    const roles = await screen.findByRole("list", { name: "角色" });
    const row = within(roles).getByRole("listitem", { name: "prefill" });
    expect(within(within(row).getByRole("list")).getAllByRole("listitem")).toHaveLength(8);
    expect(row.textContent).not.toMatch(/[✓✗]/);
    expect(screen.queryByRole("group", { name: /什么时候有位置$/ })).toBeNull();
  });

  it("a role no machine may take: no squares, ✗ — its job never placed (reason never)", async () => {
    stubFetch({ "/api/jobs/co4dj/wait": { ...placing, placing: false, reason: "never", groups: [{ clusters: ["st"], parts: [{ role: "x", replicas: 1, gpus: 8, cpus: 8, fits: false, machines: [] }] }] } });
    renderWithProviders(<JobWait job={job} />);
    const row = within(await screen.findByRole("list", { name: "角色" })).getByRole("listitem", { name: "x" });
    expect(row.textContent).toContain("✗");
    expect(within(row).queryAllByRole("list")).toHaveLength(0);
  });
});
