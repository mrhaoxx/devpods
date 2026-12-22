import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { Sidebar } from "./Sidebar";
import { renderWithProviders, stubFetch, stubMe } from "../test/render";

describe("Sidebar", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("shows both credit links only with reservations enabled and highlights just the current page", async () => {
    stubFetch({});
    const off = stubMe();
    const view = renderWithProviders(<Sidebar me={off} />, { me: off });
    expect(screen.queryByRole("link", { name: /节点预约/ })).toBeNull();
    expect(screen.queryByRole("link", { name: "我的预约与额度" })).toBeNull();
    view.unmount();
    const me = stubMe({ features: { ...off.features, reservations: true } });
    renderWithProviders(<Sidebar me={me} />, { me, route: "/credit-reservations" });
    const links = screen.getAllByRole("link");
    const index = links.indexOf(screen.getByRole("link", { name: "节点预约" }));
    expect(links[index].getAttribute("href")).toBe("/reservations");
    const booking = screen.getByRole("link", { name: "节点预约（Credit）" });
    const mine = screen.getByRole("link", { name: "我的预约与额度" });
    expect(links[index + 1]).toBe(booking);
    expect(links[index + 2]).toBe(mine);
    expect(booking.getAttribute("href")).toBe("/credit-reservations");
    expect(mine.getAttribute("href")).toBe("/credit-reservations/mine");
    expect(booking.getAttribute("aria-current")).toBe("page");
    expect(mine.hasAttribute("aria-current")).toBe(false);
    fireEvent.click(mine);
    await waitFor(() => expect(mine.getAttribute("aria-current")).toBe("page"));
    expect(booking.hasAttribute("aria-current")).toBe(false);
  });

  it("places Credit management after users for admins with reservations enabled", () => {
    stubFetch({});
    const me = stubMe({ admin: true, features: { ...stubMe().features, reservations: true } });
    const view = renderWithProviders(<Sidebar me={me} />, { me });
    const links = screen.getAllByRole("link");
    const next = links[links.indexOf(screen.getByRole("link", { name: /用户与配额/ })) + 1];
    expect(next.getAttribute("href")).toBe("/admin/credits");
    view.unmount();
    renderWithProviders(<Sidebar me={{ ...me, admin: false }} />, { me: { ...me, admin: false } });
    expect(screen.queryByRole("link", { name: "Credit 管理" })).toBeNull();
  });

  it("a non-admin with grants sees what they grant", async () => {
    stubFetch({ "/api/devpods": { items: [] } });
    const me = stubMe({ permissions: { viewAudit: true, setReservable: true, disconnectSessions: false } });
    renderWithProviders(<Sidebar me={me} />, { me });
    expect(await screen.findByRole("link", { name: /会话 \/ 回放/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: /告警/ })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /访问记录/ })).toBeNull();
    expect(screen.getByRole("link", { name: /我管理的机器/ })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /全部 DevPod/ })).toBeNull();
  });

  it("without grants, none of it", async () => {
    stubFetch({ "/api/devpods": { items: [] } });
    const me = stubMe();
    renderWithProviders(<Sidebar me={me} />, { me });
    await screen.findAllByRole("link");
    expect(screen.queryByRole("link", { name: /会话 \/ 回放/ })).toBeNull();
    expect(screen.queryByRole("link", { name: /我管理的机器/ })).toBeNull();
  });

  it("我的任务 only where the queue is on; 全部任务 for admins there", async () => {
    stubFetch({});
    const off = stubMe();
    const first = renderWithProviders(<Sidebar me={off} />, { me: off });
    expect(screen.queryByRole("link", { name: /任务/ })).toBeNull();
    expect(screen.queryByRole("link", { name: /集群状态/ })).toBeNull();
    first.unmount();
    const on = stubMe({ features: { ...stubMe().features, queue: true } });
    const second = renderWithProviders(<Sidebar me={on} />, { me: on });
    expect(screen.getByRole("link", { name: /我的任务/ }).getAttribute("href")).toBe("/queue");
    expect(screen.getByRole("link", { name: /集群状态/ }).getAttribute("href")).toBe("/cluster");
    expect(screen.queryByRole("link", { name: /全部任务/ })).toBeNull();
    second.unmount();
    const admin = stubMe({ admin: true, features: { ...stubMe().features, queue: true } });
    renderWithProviders(<Sidebar me={admin} />, { me: admin });
    expect(screen.getByRole("link", { name: /全部任务/ }).getAttribute("href")).toBe("/admin/queue");
  });
});
