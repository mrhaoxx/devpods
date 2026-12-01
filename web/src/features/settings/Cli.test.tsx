import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { Cli } from "./Cli";
import { stubMe } from "../../test/render";

describe("the SSH CLI on the settings page", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("says how to reach it through the gateway, each line copyable", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    render(<Cli me={stubMe({ user: "alice", cli: "devpod", ssh: { host: "gw.example", port: 2222 } })} />);
    expect(screen.getByText("ssh -p 2222 alice+devpod@gw.example")).toBeTruthy();
    expect(screen.getByText("ssh -p 2222 alice+devpod@gw.example list")).toBeTruthy();
    expect(screen.getByText(/Host devpod\s+HostName gw\.example\s+Port 2222\s+User alice\+devpod/)).toBeTruthy();
    fireEvent.click(screen.getAllByRole("button", { name: "复制" })[1]);
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("ssh -p 2222 alice+devpod@gw.example list"));
  });

  it("logs in the way a DevPod does: no -p on 22, the route's suffix after the name", () => {
    render(<Cli me={stubMe({ user: "alice", cli: "devpod", ssh: { host: "gw.example", port: 22, loginSuffix: "hpc" } })} />);
    expect(screen.getByText("ssh alice+devpod+hpc@gw.example")).toBeTruthy();
  });

  it("is not there when the deployment has no CLI", () => {
    const { container } = render(<Cli me={stubMe({ user: "alice", ssh: { host: "gw.example", port: 22 } })} />);
    expect(container.innerHTML).toBe("");
  });

  it("with several gateways one is picked; each registered gateway is offered once, with the clusters it serves", () => {
    const quota = stubMe().quota;
    const usage = stubMe().usage;
    const me = stubMe({
      user: "alice",
      cli: "devpod",
      ssh: { host: "", port: 22 },
      clusters: {
        st: { quota, usage, ssh: { host: "gw-a.example", port: 22, loginSuffix: "st" } },
        yc: { quota, usage, ssh: { host: "gw-a.example", port: 22, loginSuffix: "yc" } },
        a5: { quota, usage, ssh: { host: "gw-b.example", port: 2222, loginSuffix: "a5" } },
      },
    });
    render(<Cli me={me} />);
    // the first is shown; its login carries no cluster (the CLI is told with --cluster)
    expect(screen.getByText("ssh alice+devpod@gw-a.example")).toBeTruthy();
    const pick = screen.getByLabelText("网关") as HTMLSelectElement;
    expect([...pick.options].map((o) => o.textContent)).toEqual(["gw-a.example（st、yc）", "gw-b.example:2222（a5）"]);
    fireEvent.change(pick, { target: { value: "1" } });
    expect(screen.getByText("ssh -p 2222 alice+devpod@gw-b.example")).toBeTruthy();
  });

  it("with no gateway's address known it says so, and makes none up", () => {
    render(<Cli me={stubMe({ user: "alice", cli: "devpod", ssh: { host: "", port: 22 } })} />);
    expect(screen.getByText(/还没有登记网关的 SSH 地址/)).toBeTruthy();
    expect(screen.queryByText(/^ssh /)).toBeNull();
  });
});
