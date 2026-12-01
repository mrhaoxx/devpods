// The DevPod CLI over SSH: how to reach it through a gateway, each line
// copyable. The gateways are those the console knows an address of — its
// own setting, and each registered gateway that serves a cluster; with
// several, one is picked.
import { useState } from "react";
import { type Me } from "../../data/api";
import { CopyBlock, CopyField } from "../../design/Copy";
import { Notice, Select } from "../../design/Form";
import { Panel } from "../../design/Panel";

type Gateway = { host: string; port: number; suffix?: string; clusters: string[] };

/** gatewaysOf: where the CLI can be reached, each address once, with the clusters it serves. */
export function gatewaysOf(me: Me): Gateway[] {
  const out: Gateway[] = [];
  const add = (host: string, port: number, suffix: string | undefined, cluster?: string) => {
    if (!host) return;
    let g = out.find((x) => x.host === host && x.port === port);
    if (!g) out.push((g = { host, port, suffix, clusters: [] }));
    if (cluster) g.clusters.push(cluster);
  };
  // the console's own setting logs in with its route's suffix; a registered
  // gateway's suffix is a cluster's name, which the CLI is told with --cluster
  add(me.ssh?.host ?? "", me.ssh?.port ?? 22, me.ssh?.loginSuffix || undefined);
  for (const [name, c] of Object.entries(me.clusters ?? {})) if (c.ssh) add(c.ssh.host, c.ssh.port, undefined, name);
  return out;
}

export function Cli({ me }: { me: Me }) {
  const gateways = me.cli ? gatewaysOf(me) : [];
  const [picked, setPicked] = useState(0);
  if (!me.cli) return null;
  if (gateways.length === 0)
    return (
      <Panel title="命令行（SSH）">
        <div className="p-3">
          <Notice tone="idle">这个部署还没有登记网关的 SSH 地址，命令行暂时没有可连的入口；请管理员在网关设置里填上地址。</Notice>
        </div>
      </Panel>
    );
  const gw = gateways[Math.min(picked, gateways.length - 1)];
  const { host, port } = gw;
  const login = `${me.user}+${me.cli}${gw.suffix ? `+${gw.suffix}` : ""}`;
  const base = `ssh ${port !== 22 ? `-p ${port} ` : ""}${login}@${host}`;
  const line = (cmd: string, what: string) => (
    <div className="space-y-0.5">
      <div className="text-[11px] text-muted">{what}</div>
      <CopyField value={cmd} />
    </div>
  );
  return (
    <Panel title="命令行（SSH）">
      <div className="space-y-3 p-3 text-xs">
        {gateways.length > 1 && (
          <label className="flex items-center gap-2">
            <span className="text-muted">网关</span>
            <Select aria-label="网关" className="w-auto" value={picked} onChange={(e) => setPicked(Number(e.target.value))}>
              {gateways.map((g, i) => (
                <option key={`${g.host}:${g.port}`} value={i}>
                  {g.host}
                  {g.port !== 22 ? `:${g.port}` : ""}
                  {g.clusters.length > 0 ? `（${g.clusters.join("、")}）` : ""}
                </option>
              ))}
            </Select>
            <span className="text-[11px] text-faint">从哪个网关进都能管理全部集群</span>
          </label>
        )}
        {line(base, "交互式：进入 devpod> 提示符，逐条输入命令")}
        {line(`${base} list`, "执行一条命令：列出你的 DevPod")}
        {line(`${base} help`, "全部命令和用法（help <命令> 看某一条）")}
        <div className="space-y-1">
          <div className="text-[11px] text-muted">写进 ~/.ssh/config 后可简写为 ssh devpod list：</div>
          <CopyBlock value={`Host devpod\n    HostName ${host}\n    Port ${port}\n    User ${login}`} />
        </div>
      </div>
    </Panel>
  );
}
