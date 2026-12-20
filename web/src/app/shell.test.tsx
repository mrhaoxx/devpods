import { afterEach, describe, expect, it } from "vitest";
import { act, screen, waitFor, within } from "@testing-library/react";
import { useLocation } from "react-router-dom";
import { vi } from "vitest";
import { AppRoutes } from "./routes";
import { renderWithProviders, stubFetch, stubMe } from "../test/render";
import { LiveHub } from "../data/live/LiveHub";
import { devpodsStream } from "../data/live/streams";
import type { SseHandlers } from "../data/sse";

function Where() {
  const loc = useLocation();
  return <div data-testid="where">{loc.pathname}</div>;
}

const app = () => (
  <>
    <AppRoutes />
    <Where />
  </>
);

const empty = { items: [], pods: {} };

describe("console shell and routes", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("shows a read-only profile, keeping the display name and the provider's apart", async () => {
    stubFetch({ "/api/me/pubkeys": { pubkeys: [] }, "/api/devpods": empty });
    const me = stubMe({ displayName: "小张", oidcDisplayName: "张三", loginMethod: "oidc", oidcName: "飞书" });
    me.features.oidcAuth = true;
    me.features.passwordAuth = false;
    renderWithProviders(app(), { route: "/settings", me });
    const profile = (await screen.findByRole("heading", { name: "个人信息" })).closest("section")!;
    for (const text of ["alice", "小张", "飞书", "飞书 姓名", "张三", "普通用户"]) {
      expect(within(profile).getByText(text)).toBeTruthy();
    }
    expect(profile.querySelector("input, select, textarea, button, [contenteditable]")).toBeNull();
    const account = screen.getByRole("link", { name: "小张（alice）" });
    expect(account.getAttribute("href")).toBe("/settings");
    expect(account.title).toBe("小张（alice）");
  });

  it.each([["password", "用户名密码"], ["ldap", "LDAP"], ["oauth", "GitLab"], ["", "未记录"]] as const)(
    "shows the current %s login and falls back to the username without a display name",
    async (loginMethod, label) => {
      stubFetch({ "/api/me/pubkeys": { pubkeys: [] }, "/api/devpods": empty });
      const me = stubMe({ loginMethod, admin: true, displayName: " ", oidcDisplayName: "old name" });
      renderWithProviders(app(), { route: "/settings", me });
      expect(await screen.findByText(label)).toBeTruthy();
      expect(screen.getByText("管理员")).toBeTruthy();
      expect(screen.getByText("未设置")).toBeTruthy();
      expect(screen.queryByText(/姓名$/)).toBeNull();
      expect(screen.queryByText("old name")).toBeNull();
      expect(screen.getByRole("link", { name: "alice" })).toBeTruthy();
    },
  );

  it("redirects /settings/pubkeys and /settings/password to /settings", async () => {
    stubFetch({ "/api/me/pubkeys": { pubkeys: [] }, "/api/devpods": empty });
    for (const route of ["/settings/pubkeys", "/settings/password"]) {
      const r = renderWithProviders(app(), { route });
      await waitFor(() => expect(screen.getByTestId("where").textContent).toBe("/settings"));
      r.unmount();
    }
  });

  it("redirects /admin/topology to /admin/nodes", async () => {
    stubFetch({ "/api/devpods": empty });
    renderWithProviders(app(), { route: "/admin/topology", me: stubMe({ admin: true }) });
    await waitFor(() => expect(screen.getByTestId("where").textContent).toBe("/admin/nodes"));
  });

  it("redirects /audit/sessions/abc to /sessions/abc", async () => {
    stubFetch({ "/api/devpods": empty });
    renderWithProviders(app(), { route: "/audit/sessions/abc" });
    await waitFor(() => expect(screen.getByTestId("where").textContent).toBe("/sessions/abc"));
  });

  it("non-admin visiting /admin/users is sent to / and sees no 集群 group", async () => {
    stubFetch({ "/api/devpods": empty });
    renderWithProviders(app(), { route: "/admin/users?user=alice" });
    await waitFor(() => expect(screen.getByTestId("where").textContent).toBe("/"));
    expect(screen.queryByText(/集群/)).toBeNull();
  });

  it("admin sees 集群 and 审计 groups", async () => {
    stubFetch({ "/api/devpods": empty });
    renderWithProviders(app(), { route: "/settings", me: stubMe({ admin: true }) });
    expect(await screen.findByText("── 集群")).toBeTruthy();
    expect(screen.getByText("── 审计")).toBeTruthy();
    expect(screen.getByRole("link", { name: /用户与配额/ })).toBeTruthy();
  });

  it("audit entries hidden when features.audit is false", async () => {
    stubFetch({ "/api/devpods": empty });
    const me = stubMe({ admin: true });
    me.features.audit = false;
    renderWithProviders(app(), { route: "/settings", me });
    expect(await screen.findByText("── 集群")).toBeTruthy();
    expect(screen.queryByText("── 审计")).toBeNull();
    expect(screen.queryByRole("link", { name: /我的会话/ })).toBeNull();
  });

  it("shows 实时数据重连中… while a stream is reconnecting", async () => {
    stubFetch({ "/api/devpods": empty, "/api/me/pubkeys": { pubkeys: [] } });
    let h: SseHandlers | undefined;
    const hub = new LiveHub({
      open: (_u, handlers) => {
        h = handlers;
        return () => {};
      },
    });
    const me = stubMe();
    me.features.telemetry = true;
    renderWithProviders(app(), { route: "/settings", me, hub });
    await screen.findByText("SSH 公钥");
    expect(screen.queryByText("实时数据重连中…")).toBeNull();
    act(() => {
      hub.acquire(devpodsStream("mine"));
      h!.onError();
    });
    expect(screen.getByText("实时数据重连中…")).toBeTruthy();
  });

  it("keys kept elsewhere are listed with their last use, not edited; a password kept elsewhere is not shown at all", async () => {
    stubFetch({
      "/api/me/pubkeys": { pubkeys: [], keys: [{ key: "ssh-ed25519 AAAA", fingerprint: "SHA256:abc", lastUsed: "2026-12-01T02:03:04Z" }, { key: "", fingerprint: "SHA256:old", lastUsed: null }] },
      "/api/devpods": empty,
    });
    const me = stubMe();
    me.features.pubkeySelfService = false;
    me.features.passwordAuth = true;
    me.hasPassword = false;
    renderWithProviders(app(), { route: "/settings", me });
    expect(await screen.findByText("SHA256:abc")).toBeTruthy();
    expect(screen.getByText("12-01 10:03:04")).toBeTruthy();
    expect(screen.getByText("90 天内未使用")).toBeTruthy();
    expect(screen.queryByLabelText("SSH 公钥")).toBeNull();
    expect(screen.queryByRole("button", { name: "保存公钥" })).toBeNull();
    expect(screen.queryByRole("button", { name: "修改密码" })).toBeNull();
    expect(screen.queryByText(/没有可修改的密码|未启用密码登录/)).toBeNull();
    expect(screen.queryByText(/ssh\/config 示例/)).toBeNull();
  });

  it("配置 sits in the sidebar for everyone, after 我的镜像", async () => {
    stubFetch({ "/api/devpods": empty });
    const me = stubMe();
    me.features.snapshots = true;
    renderWithProviders(app(), { route: "/settings", me });
    const link = await screen.findByRole("link", { name: "配置" });
    expect(link.getAttribute("href")).toBe("/configs");
    const labels = screen.getAllByRole("link").map((a) => a.getAttribute("href"));
    expect(labels.indexOf("/configs")).toBe(labels.indexOf("/images") + 1);
  });

  // The sidebar is 180px wide: a label that does not fit is cut off.
  it("the settings entry has a label short enough for the sidebar", async () => {
    stubFetch({ "/api/devpods": empty });
    renderWithProviders(app(), { route: "/" });
    const link = await screen.findByRole("link", { name: /账号与凭证/ });
    expect(link.getAttribute("href")).toBe("/settings");
    expect(link.getAttribute("title")).toBe("个人信息、SSH 公钥、访问令牌、镜像仓库凭证");
  });

  // Visually hidden labels in a long table are absolutely positioned: with
  // no positioned ancestor they sit in the page, far below the window, and
  // give the page a scrollbar and an empty tail of its own. The scrolling
  // region is their containing block.
  it("the page's scrolling region contains what is positioned inside it", async () => {
    stubFetch({ "/api/devpods": empty });
    renderWithProviders(app(), { route: "/" });
    const main = await screen.findByRole("main");
    expect(main.className).toMatch(/(^| )relative( |$)/);
    expect(main.className).toMatch(/overflow-y-auto/);
  });
});
