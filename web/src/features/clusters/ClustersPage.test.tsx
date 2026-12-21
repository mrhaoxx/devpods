import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { renderWithProviders, stubFetch } from "../../test/render";
import { ClustersPage } from "./ClustersPage";

const mulan = {
  name: "mulan",
  displayName: "木兰",
  connected: true,
  joined: true,
  lastSeen: new Date().toISOString(),
  capabilities: ["snapshots", "reservations"],
  agentVersion: "v0.7.0",
  controllerVersion: "v0.7.0",
  kubernetesVersion: "v1.36.4",
  createdAt: new Date().toISOString(),
  link: { since: new Date(Date.now() - 3 * 3600e3).toISOString(), rttMs: 2.4, rxRate: 2048, txRate: 512, rx: 1 << 30, tx: 1 << 20, streams: 3, idle: 4 },
};
const fresh = { name: "st2", connected: false, joined: false, tokenExpires: new Date(Date.now() + 3600e3).toISOString(), createdAt: new Date().toISOString() };
const paused = { ...mulan, name: "old", displayName: "", connected: false, paused: true };

const row = (name: string) => screen.getByText(name).closest("tr") as HTMLElement;

describe("集群 page", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("shows each cluster's state, versions and what it offers", async () => {
    stubFetch({ "GET /api/admin/clusters": { items: [mulan, fresh, paused] } });
    renderWithProviders(<ClustersPage />);
    await screen.findByText("mulan");
    const m = within(row("mulan"));
    expect(m.getByText("木兰")).toBeTruthy();
    expect(m.getByText("已连接")).toBeTruthy();
    // its agent's link: up 3 hours, 2.4 ms, 2 KiB/s in and 512 B/s out
    expect(m.getByText(/已连 3h/)).toBeTruthy();
    expect(m.getByText("2.4 ms")).toBeTruthy();
    expect(m.getByText(/\/s \/ .*\/s/).textContent).toBe("2.0K/s / 512/s");
    expect(m.getByText(/v0\.7\.0/)).toBeTruthy();
    expect(m.getByText("snapshots")).toBeTruthy();
    expect(within(row("st2")).getByText("等待加入")).toBeTruthy();
    expect(within(row("old")).getByText("已暂停")).toBeTruthy();
  });

  it("registering a cluster shows the join command, once", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [mulan] },
      "POST /api/admin/clusters": { cluster: fresh, joinToken: "dpj_secret", command: "helm upgrade --install devpod … --set agent.joinToken=dpj_secret" },
    });
    renderWithProviders(<ClustersPage />);
    fireEvent.click(await screen.findByRole("button", { name: "新建集群" }));
    const dlg = within(await screen.findByRole("dialog"));
    fireEvent.change(dlg.getByLabelText("名称"), { target: { value: "st2" } });
    fireEvent.change(dlg.getByLabelText("显示名"), { target: { value: "ST2" } });
    fireEvent.click(dlg.getByRole("button", { name: "创建" }));
    expect(await screen.findByText(/agent\.joinToken=dpj_secret/)).toBeTruthy();
    expect(screen.getByText(/只显示这一次/)).toBeTruthy();
    const post = calls.find((c) => c.method === "POST");
    expect(JSON.parse(post!.body!)).toEqual({ name: "st2", displayName: "ST2" });
  });

  it("a bad name is said before anything is sent", async () => {
    const calls = stubFetch({ "GET /api/admin/clusters": { items: [] } });
    renderWithProviders(<ClustersPage />);
    fireEvent.click(await screen.findByRole("button", { name: "新建集群" }));
    const dlg = within(await screen.findByRole("dialog"));
    fireEvent.change(dlg.getByLabelText("名称"), { target: { value: "devpod" } });
    expect((dlg.getByRole("button", { name: "创建" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(dlg.getByLabelText("名称"), { target: { value: "Bad_Name" } });
    expect((dlg.getByRole("button", { name: "创建" }) as HTMLButtonElement).disabled).toBe(true);
    expect(calls.filter((c) => c.method === "POST").length).toBe(0);
  });

  it("pausing and removing ask first", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [mulan] },
      "PATCH /api/admin/clusters/mulan": { ...mulan, paused: true },
      "DELETE /api/admin/clusters/mulan": new Response(null, { status: 204 }),
    });
    renderWithProviders(<ClustersPage />);
    await screen.findByText("mulan");
    fireEvent.click(within(row("mulan")).getByRole("button", { name: "暂停" }));
    expect(calls.some((c) => c.method === "PATCH")).toBe(false);
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "暂停" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.body === JSON.stringify({ paused: true }))).toBe(true));

    fireEvent.click(within(row("mulan")).getByRole("button", { name: "移除" }));
    const dlg = within(await screen.findByRole("dialog"));
    const confirm = dlg.getByRole("button", { name: "移除" }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true); // the name has to be typed
    fireEvent.change(dlg.getByLabelText("输入 mulan 以确认"), { target: { value: "mulan" } });
    fireEvent.click(confirm);
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE")).toBe(true));
  });

  it("a cluster can be pointed at a gateway", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [{ ...mulan, gateway: "b300" }, { ...mulan, name: "st2", displayName: "" }] },
      "GET /api/admin/gateways": { items: [{ name: "b300", joined: true, createdAt: new Date().toISOString() }, { name: "mulan-gw", joined: true, createdAt: new Date().toISOString() }] },
      "PATCH /api/admin/clusters/st2": { ...mulan, name: "st2", gateway: "mulan-gw" },
    });
    renderWithProviders(<ClustersPage />);
    await screen.findByText("st2");
    const sel = (await within(row("mulan")).findByLabelText("mulan 的网关")) as HTMLSelectElement;
    await waitFor(() => expect(sel.value).toBe("b300"));
    const other = within(row("st2")).getByLabelText("st2 的网关") as HTMLSelectElement;
    expect(other.value).toBe("");
    fireEvent.change(other, { target: { value: "mulan-gw" } });
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe(JSON.stringify({ gateway: "mulan-gw" })));
  });

  it("a new token is shown once and warns that the agent is withdrawn", async () => {
    stubFetch({
      "GET /api/admin/clusters": { items: [mulan] },
      "POST /api/admin/clusters/mulan/token": { cluster: { ...mulan, joined: false }, joinToken: "dpj_new", command: "helm … dpj_new" },
    });
    renderWithProviders(<ClustersPage />);
    await screen.findByText("mulan");
    fireEvent.click(within(row("mulan")).getByRole("button", { name: "重新签发" }));
    const dlg = within(await screen.findByRole("dialog"));
    expect(dlg.getByText(/现有 agent 将不再被接受/)).toBeTruthy();
    fireEvent.click(dlg.getByRole("button", { name: "重新签发" }));
    expect(await screen.findByText(/dpj_new/)).toBeTruthy();
  });
  it("reservations by cards and cores are allowed per cluster: off by default, switched on and off", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [mulan, { ...mulan, name: "st2", displayName: "", partialReservations: true }] },
      "PATCH /api/admin/clusters/mulan": { ...mulan, partialReservations: true },
    });
    renderWithProviders(<ClustersPage />);
    await screen.findByText("st2");
    const box = (await within(row("mulan")).findByLabelText("mulan 可按卡/核预约")) as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect((within(row("st2")).getByLabelText("st2 可按卡/核预约") as HTMLInputElement).checked).toBe(true);
    fireEvent.click(box);
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe(JSON.stringify({ partialReservations: true })));
  });
  it("overrides the shared credit mode and can restore inheritance, keeping the partial setting", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [
        { ...mulan, creditReservations: true, creditReservationsOverride: true, partialReservations: true },
        { ...mulan, name: "st2", displayName: "", creditReservations: false },
      ] },
      "PATCH /api/admin/clusters/mulan": {},
      "PATCH /api/admin/clusters/st2": {},
    });
    renderWithProviders(<ClustersPage />);
    const toggle = (await screen.findByLabelText("mulan 配额制预约")) as HTMLSelectElement;
    const partial = screen.getByLabelText("mulan 可按卡/核预约") as HTMLInputElement;
    expect(toggle.value).toBe("true");
    expect(partial.disabled && partial.checked).toBe(true);
    fireEvent.change(toggle, { target: { value: "default" } });
    await waitFor(() => expect(toggle.disabled).toBe(false));
    fireEvent.change(screen.getByLabelText("st2 配额制预约"), { target: { value: "true" } });
    await waitFor(() => expect(calls.filter((c) => c.method === "PATCH").map((c) => JSON.parse(c.body!))).toEqual([
      { creditReservations: null }, { creditReservations: true },
    ]));
  });
  it("a cluster's partitions are edited: names apart by spaces or commas, saved when left", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [mulan, { ...mulan, name: "st2", displayName: "", partitions: ["gpu"] }] },
      "PATCH /api/admin/clusters/mulan": { ...mulan, partitions: ["big", "gpu"] },
    });
    renderWithProviders(<ClustersPage />);
    await screen.findByText("st2");
    expect((within(row("st2")).getByLabelText("st2 的分区") as HTMLInputElement).value).toBe("gpu");
    const box = within(row("mulan")).getByLabelText("mulan 的分区") as HTMLInputElement;
    expect(box.value).toBe("");
    fireEvent.change(box, { target: { value: "gpu, big" } });
    fireEvent.blur(box);
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toBe(JSON.stringify({ partitions: ["gpu", "big"] })));
  });

  it("a cluster's environment is edited as rows of name and value; a pasted block of NAME=value lines fills them", async () => {
    const calls = stubFetch({
      "GET /api/admin/clusters": { items: [{ ...mulan, env: [{ name: "MODEL_DIR", value: "/mnt/models" }] }] },
      "PATCH /api/admin/clusters/mulan": mulan,
    });
    renderWithProviders(<ClustersPage />);
    fireEvent.click(await screen.findByRole("button", { name: "mulan 的环境变量" }));
    expect((screen.getByLabelText("变量 1 的名字") as HTMLInputElement).value).toBe("MODEL_DIR");
    fireEvent.click(screen.getByRole("button", { name: "添加变量" }));
    // a name the environment would not take is said, and cannot be saved
    fireEvent.change(screen.getByLabelText("变量 2 的名字"), { target: { value: "2 bad" } });
    expect(screen.getByText(/不以数字开头/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "保存" }) as HTMLButtonElement).disabled).toBe(true);
    // pasted lines: one row each
    fireEvent.paste(screen.getByLabelText("变量 2 的名字"), { clipboardData: { getData: () => "export NIC=mlx5_0\nHF_ENDPOINT=http://hf.local\n" } });
    expect((screen.getByLabelText("变量 3 的值") as HTMLInputElement).value).toBe("http://hf.local");
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() =>
      expect(calls.find((c) => c.method === "PATCH")?.body).toBe(
        JSON.stringify({ env: [{ name: "MODEL_DIR", value: "/mnt/models" }, { name: "NIC", value: "mlx5_0" }, { name: "HF_ENDPOINT", value: "http://hf.local" }] }),
      ),
    );
  });
});
