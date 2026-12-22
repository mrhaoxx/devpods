import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen } from "@testing-library/react";
import { renderWithProviders, stubFetch } from "../test/render";
import { OIDCLinkPage } from "./OIDCLinkPage";
import { LoginPage } from "./LoginPage";

const pending = { provider: "GitLab", flow: "id", subject: "usr", displayName: "张三", ldap: true, password: true };
const failure = (message: string) => new Response(JSON.stringify({ code: "CONFLICT", message }), { status: 409 });

describe("OIDC login", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("offers only the provider on the login page", async () => {
    stubFetch({ "/api/auth/config": { oidc: true, oidcName: "GitLab", password: false } });
    renderWithProviders(<LoginPage />);
    expect((await screen.findByText("使用 GitLab 登录")).getAttribute("href")).toBe("/auth/oidc/login");
    expect(screen.queryByLabelText("密码")).toBeNull();
  });

  it("shows the password form to admins at /login?admin only", async () => {
    stubFetch({ "/api/auth/config": { oidc: true, oidcName: "GitLab", adminPassword: true, password: false } });
    const plain = renderWithProviders(<LoginPage />, { route: "/login" });
    expect((await screen.findByText("使用 GitLab 登录")).getAttribute("href")).toBe("/auth/oidc/login");
    expect(screen.queryByLabelText("密码")).toBeNull();
    expect(screen.queryByText(/管理员/)).toBeNull();
    plain.unmount();
    renderWithProviders(<LoginPage />, { route: "/login?admin" });
    expect(await screen.findByLabelText("密码")).toBeTruthy();
    expect(screen.getByText("使用 GitLab 登录")).toBeTruthy();
  });

  it("shows no password form at /login?admin where passwords sign no one in", async () => {
    stubFetch({ "/api/auth/config": { oidc: true, oidcName: "GitLab", adminPassword: false, password: false } });
    renderWithProviders(<LoginPage />, { route: "/login?admin" });
    await screen.findByText("使用 GitLab 登录");
    expect(screen.queryByLabelText("密码")).toBeNull();
  });

  for (const method of ["password", "ldap"] as const) {
    it(`verifies ${method} separately and only confirms the server's target`, async () => {
      const calls = stubFetch({
        "/api/auth/oidc/pending": pending,
        [`POST /api/auth/oidc/verify/${method}`]: (_: URL, init: RequestInit) => {
          expect(new Headers(init.headers).get("X-OIDC-Flow")).toBe("id");
          return { ...pending, proof: "proof", username: "verified-user", method };
        },
        "POST /api/auth/oidc/bind": failure("账号已变更"),
      });
      renderWithProviders(<OIDCLinkPage />);
      fireEvent.click(await screen.findByText("绑定已有账号"));
      expect(screen.getByText("GitLab 姓名 · 张三")).toBeTruthy();
      fireEvent.click(screen.getByText(method === "ldap" ? "使用 LDAP 验证" : "使用用户名密码验证"));
      fireEvent.change(screen.getByLabelText("DevPods 用户名"), { target: { value: "alice" } });
      fireEvent.change(screen.getByLabelText(method === "ldap" ? "LDAP 密码" : "原账号密码"), { target: { value: "pass" } });
      fireEvent.click(screen.getByText("验证账号"));
      expect(await screen.findByText("verified-user")).toBeTruthy();
      expect(calls).toHaveLength(2);
      fireEvent.click(screen.getByRole("button", { name: "确认绑定" }));
      expect(await screen.findByText("账号已变更")).toBeTruthy();
      expect(JSON.parse(calls[2].body!)).toEqual({ proof: "proof" });
    });
  }

  it("resumes at confirmation with a proof and hides disabled methods", async () => {
    stubFetch({ "/api/auth/oidc/pending": { ...pending, password: false, username: "gl-alice", proof: "one", method: "ldap" } });
    renderWithProviders(<OIDCLinkPage />);
    expect(await screen.findByText("gl-alice")).toBeTruthy();
    fireEvent.click(screen.getByText("返回"));
    fireEvent.click(screen.getByText("绑定已有账号"));
    expect(screen.getByText("使用 LDAP 验证")).toBeTruthy();
    expect(screen.queryByText("使用用户名密码验证")).toBeNull();
  });

  it("allows choosing a new name without a password", async () => {
    const calls = stubFetch({
      "/api/auth/oidc/pending": { provider: "OIDC", flow: "id", subject: "usr" },
      "POST /api/auth/oidc/register": failure("用户名已被占用"),
    });
    renderWithProviders(<OIDCLinkPage />);
    fireEvent.click(await screen.findByText("创建新账号"));
    fireEvent.change(screen.getByLabelText("DevPods 用户名"), { target: { value: "alice" } });
    fireEvent.click(screen.getByText("创建并登录"));
    expect(await screen.findByText("用户名已被占用")).toBeTruthy();
    expect(JSON.parse(calls[1].body!)).toEqual({ username: "alice" });
  });
});
