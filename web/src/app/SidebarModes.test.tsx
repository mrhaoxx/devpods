import { afterEach, describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { Sidebar } from "./Sidebar";
import { renderWithProviders, stubFetch, stubMe } from "../test/render";

describe("Sidebar and reservation modes", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("a console without modes lists the console's own reservations only", async () => {
    stubFetch({ "/api/devpods": { items: [] } });
    const me = stubMe({ features: { ...stubMe().features, reservations: true } });
    renderWithProviders(<Sidebar me={me} />, { me });
    expect((await screen.findByRole("link", { name: /^▥\s*节点预约$|节点预约$/ })).getAttribute("href")).toBe("/reservations");
    expect(screen.queryByRole("link", { name: /Credit/ })).toBeNull();
    expect(screen.queryByRole("link", { name: /我的预约与额度/ })).toBeNull();
  });

  it("credit's items where a cluster the user sees uses it; its admin page while it is enabled", async () => {
    stubFetch({ "/api/devpods": { items: [] } });
    const on = stubMe({ features: { ...stubMe().features, reservations: true, reservationModes: ["credit"], reservationModesEnabled: ["credit"] } });
    const first = renderWithProviders(<Sidebar me={on} />, { me: on });
    expect((await screen.findByRole("link", { name: /节点预约（Credit）/ })).getAttribute("href")).toBe("/reservations/credit");
    expect(screen.getByRole("link", { name: /我的预约与额度/ }).getAttribute("href")).toBe("/reservations/credit/mine");
    expect(screen.queryByRole("link", { name: /Credit 管理/ })).toBeNull(); // not an admin
    first.unmount();
    const admin = stubMe({ admin: true, features: { ...stubMe().features, reservations: true, reservationModes: [], reservationModesEnabled: ["credit"] } });
    renderWithProviders(<Sidebar me={admin} />, { me: admin });
    expect((await screen.findByRole("link", { name: /Credit 管理/ })).getAttribute("href")).toBe("/admin/reservations/credit");
    expect(screen.queryByRole("link", { name: /节点预约（Credit）/ })).toBeNull(); // no cluster uses it
  });
});
