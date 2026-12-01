import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { Tokens } from "./Tokens";
import { renderWithProviders, stubFetch } from "../../test/render";

const scopes = [
  { id: "devpods:read", group: "DevPod", label: "查看 DevPod" },
  { id: "devpods:power", group: "DevPod", label: "启动、休眠" },
];

describe("Tokens", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("creates a token with the picked scopes and shows it once", async () => {
    const calls = stubFetch({
      "/api/me/tokens": { items: [], scopes },
      "/api/devpods": { items: [], pods: {} },
      "POST /api/me/tokens": { token: "dpt_abc_secret", info: {} },
    });
    renderWithProviders(<Tokens />);
    fireEvent.click(await screen.findByRole("button", { name: "新建令牌" }));
    const create = screen.getByRole("button", { name: "创建令牌" }) as HTMLButtonElement;
    expect(create.disabled).toBe(true); // needs a name
    fireEvent.change(screen.getByLabelText("名称"), { target: { value: "ci" } });
    fireEvent.click(screen.getByLabelText("devpods:power"));
    fireEvent.click(create);
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toBe('{"name":"ci","scopes":["devpods:read","devpods:power"],"devpods":[],"expiresInDays":30}'));
    expect(await screen.findByText(/只显示这一次/)).toBeTruthy();
    expect(screen.getByText("dpt_abc_secret")).toBeTruthy();
  });

  it("with several clusters a token can be held to some of them", async () => {
    const calls = stubFetch({
      "/api/me/tokens": { items: [{ id: "t1", name: "old", scopes: ["devpods:read"], devpods: [], clusters: ["st2"], createdAt: "2026-11-01T00:00:00Z", expiresAt: null, expired: false }], scopes },
      "/api/devpods": { items: [], pods: {} },
      "POST /api/me/tokens": { token: "dpt_abc_secret", info: {} },
    });
    renderWithProviders(<Tokens />, {
      clusters: [
        { name: "mulan", displayName: "木兰", connected: true },
        { name: "st2", connected: true },
      ],
    });
    // an existing token says where it reaches
    expect(await screen.findByText("st2")).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "新建令牌" }));
    fireEvent.change(screen.getByLabelText("名称"), { target: { value: "ci" } });
    const create = screen.getByRole("button", { name: "创建令牌" }) as HTMLButtonElement;
    fireEvent.click(screen.getByLabelText("只允许访问指定的集群"));
    expect(create.disabled).toBe(true); // none picked yet
    fireEvent.click(screen.getByLabelText("集群 mulan"));
    fireEvent.click(create);
    await waitFor(() =>
      expect(calls.find((c) => c.method === "POST")?.body).toBe('{"name":"ci","scopes":["devpods:read"],"devpods":[],"expiresInDays":30,"clusters":["mulan"]}'),
    );
  });

  it("lists tokens without secrets and revokes after a confirmation", async () => {
    const calls = stubFetch({
      "/api/me/tokens": { items: [{ id: "abc", name: "ci", scopes: ["devpods:read"], devpods: ["alice-a"], createdAt: "2026-11-01T00:00:00Z", expiresAt: null, expired: false }], scopes },
      "DELETE /api/me/tokens/abc": new Response(null, { status: 204 }),
    });
    renderWithProviders(<Tokens />);
    expect(await screen.findByText("dpt_abc_…")).toBeTruthy();
    expect(screen.getByText("alice-a")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "撤销 ci" }));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "撤销" }));
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url.pathname === "/api/me/tokens/abc")).toBe(true));
  });

  const preview = (rules: { match: string }[]) => ({
    rules,
    problems: [],
    clusters: [
      {
        name: "",
        partitions: ["gpu", "cpu"],
        machines: [
          { name: "n1", gpuTotal: 8, gpuModel: "A100", use: rules.length && !rules[0].match.includes("n1") && rules[0].match !== "" && !rules[0].match.includes("partition") ? "no" : "ok", rule: 0 },
          { name: "n2", gpuTotal: 0, use: rules.length && rules[0].match.includes("n1") ? "no" : "ok", rule: rules.length ? -1 : 0 },
        ],
      },
    ],
  });
  const previewStub = (_: URL, init?: RequestInit) => preview((JSON.parse(String(init?.body)) as { rules: { match: string }[] }).rules);

  it("a token's rules are written with completion — the names there are offered as it is typed — and go with it", async () => {
    const calls = stubFetch({
      "/api/me/tokens": { items: [], scopes: [...scopes, { id: "keys:write", group: "账号", label: "修改 SSH 公钥" }] },
      "/api/devpods": { items: [], pods: {} },
      "POST /api/me/tokens:preview": previewStub,
      "POST /api/me/tokens": { token: "dpt_abc_secret", info: {} },
    });
    renderWithProviders(<Tokens />);
    fireEvent.click(await screen.findByRole("button", { name: "新建令牌" }));
    fireEvent.change(screen.getByLabelText("名称"), { target: { value: "ci" } });
    fireEvent.click(screen.getByLabelText("keys:write"));
    fireEvent.click(screen.getByLabelText("限制"));
    // a scope that would hand over the whole account cannot go with rules
    expect((screen.getByLabelText("keys:write") as HTMLInputElement).disabled).toBe(true);
    // the map shows what the token may use
    await screen.findByLabelText("n1 可用");
    expect(screen.getByText(/这个令牌能用/).textContent).toContain("2");
    // the condition: a field, an operator, then the partitions there are — taken from the list
    const box = screen.getByLabelText("规则 1 的条件") as HTMLTextAreaElement;
    fireEvent.focus(box);
    const options = () => within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent);
    expect(options().join(" ")).toContain("partition");
    fireEvent.change(box, { target: { value: "par" } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(box.value).toBe("partition ");
    fireEvent.keyDown(box, { key: "Enter" }); // "="
    expect(box.value).toBe("partition = ");
    await waitFor(() => expect(options().some((o) => o?.startsWith("gpu"))).toBe(true));
    fireEvent.mouseDown(within(screen.getByRole("listbox")).getByRole("option", { name: /^gpu/ }));
    expect(box.value).toBe("partition = gpu ");
    fireEvent.change(box, { target: { value: "partition = gpu and machine = n" } });
    expect(options().map((o) => o?.slice(0, 2))).toEqual(["n1", "n2"]);
    fireEvent.keyDown(box, { key: "Tab" });
    expect(box.value).toBe("partition = gpu and machine = n1 ");
    await screen.findByLabelText("n2 不可用");
    fireEvent.click(screen.getByLabelText("挂载家目录"));
    fireEvent.click(screen.getByLabelText("主机网络"));
    fireEvent.click(screen.getByRole("button", { name: "创建令牌" }));
    await waitFor(() =>
      expect(calls.find((c) => c.method === "POST" && c.url.pathname === "/api/me/tokens")?.body).toBe(
        '{"name":"ci","scopes":["devpods:read"],"devpods":[],"expiresInDays":30,"rules":[{"match":"partition = gpu and machine = n1","effect":{"allow":true,"privileges":{"hostNetwork":true},"noHome":true}}]}',
      ),
    );
  });

  const kept = {
    id: "t1",
    name: "ci",
    scopes: ["devpods:create"],
    devpods: [],
    createdAt: "2026-11-01T00:00:00Z",
    expiresAt: null,
    expired: false,
    rules: [{ match: "partition = gpu", effect: { allow: true, noHome: true } }],
    lastUsed: "2026-12-01T02:03:04Z",
    refused: 3,
  };

  it("the list says a token's range in words, when it was last used and how often refused; its record opens", async () => {
    const calls = stubFetch({
      "/api/me/tokens": { items: [kept], scopes },
      "/api/devpods": { items: [], pods: {} },
      "/api/me/tokens/t1/record": (u: URL) => ({
        items: [
          { ts: "2026-12-01T02:03:04Z", action: "refused", reason: "HOME_DENIED", detail: "POST /api/devpods → 403", via: "token:t1", client_ip: "10.0.0.9" },
          ...(u.searchParams.get("refused") ? [] : [{ ts: "2026-12-01T02:03:00Z", action: "use", detail: "GET /api/devpods → 200", via: "token:t1" }]),
        ],
        next: "",
      }),
    });
    renderWithProviders(<Tokens />);
    expect(await screen.findByText("partition = gpu")).toBeTruthy();
    expect(screen.getByText(/可使用 · 普通容器 · 不挂家目录/)).toBeTruthy();
    expect(screen.getByText("12-01 10:03:04")).toBeTruthy(); // to the second
    fireEvent.click(screen.getByText("被拒 3"));
    expect(await screen.findByText("HOME_DENIED")).toBeTruthy();
    expect(screen.getByText("GET /api/devpods → 200")).toBeTruthy();
    fireEvent.click(screen.getByLabelText("只看被拒绝的"));
    await waitFor(() => expect(calls.some((c) => c.url.searchParams.get("refused") === "1")).toBe(true));
    await waitFor(() => expect(screen.queryByText("GET /api/devpods → 200")).toBeNull());
  });

  it("a kept token's range is changed in place", async () => {
    const calls = stubFetch({
      "/api/me/tokens": { items: [kept], scopes },
      "/api/devpods": { items: [], pods: {} },
      "POST /api/me/tokens:preview": previewStub,
      "PATCH /api/me/tokens/t1": kept,
    });
    renderWithProviders(<Tokens />);
    fireEvent.click(await screen.findByRole("button", { name: "ci 的限制" }));
    // as kept: its condition, the home off
    const box = (await screen.findByLabelText("规则 1 的条件")) as HTMLTextAreaElement;
    expect(box.value).toBe("partition = gpu");
    expect((screen.getByLabelText("挂载家目录") as HTMLInputElement).checked).toBe(false);
    fireEvent.change(box, { target: { value: "partition in (gpu, cpu)" } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() =>
      expect(calls.find((c) => c.method === "PATCH")?.body).toBe('{"rules":[{"match":"partition in (gpu, cpu)","effect":{"allow":true,"noHome":true}}]}'),
    );
    // not narrowed: no rules at all
    fireEvent.click(await screen.findByRole("button", { name: "ci 的限制" }));
    fireEvent.click(screen.getByLabelText("不限制"));
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "PATCH").at(-1)?.body).toBe('{"rules":[]}'));
  });
});
