import * as Dialog from "@radix-ui/react-dialog";
import { useState } from "react";
import type { Me } from "../../../data/api";
import { CopyField } from "../../../design/Copy";
import { Select } from "../../../design/Form";
import { gatewaysOf } from "../../settings/Cli";

function TerminalIcon() {
  return (
    <svg aria-hidden="true" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" strokeLinecap="round">
      <rect x="2" y="4" width="20" height="16" rx="2" />
      <path d="m6 9 3 3-3 3m6 0h5" />
    </svg>
  );
}

export function CreditSkill({ me }: { me: Me }) {
  const [picked, setPicked] = useState(0);
  const gateways = me.cli ? gatewaysOf(me) : [];
  const gateway = gateways[picked] ?? gateways[0];
  const login = `${me.user}+${me.cli}${gateway?.suffix ? `+${gateway.suffix}` : ""}`;
  const port = gateway?.port || 22;
  // Validate the login and gateway before building the copyable SSH command.
  const valid = gateway && /^[\w.+-]+$/.test(login) && !login.startsWith("-") &&
    /^[\w.:%-]+$/.test(gateway.host) && Number.isInteger(port) && port > 0 && port <= 65535;
  const ssh = valid ? `ssh ${port === 22 ? "" : `-p ${port} `}${login}@${gateway.host}` : "";
  return (
    <Dialog.Root>
      <Dialog.Trigger className="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-md bg-accent px-3 text-sm font-semibold whitespace-nowrap text-surface shadow-sm transition-colors hover:bg-accent-hi">
        <TerminalIcon />
        CLI 预约
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-40 bg-black/30" />
        <Dialog.Content className="fixed top-1/2 left-1/2 z-50 flex max-h-[90dvh] w-[min(94vw,600px)] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-line bg-surface shadow-xl">
          <header className="flex items-center justify-between border-b border-line px-5 py-3">
            <Dialog.Title className="flex items-center gap-2 text-base font-semibold"><TerminalIcon /> CLI 预约</Dialog.Title>
            <Dialog.Close className="rounded-md border border-line-strong px-2.5 py-1 text-xs hover:bg-sunk">关闭</Dialog.Close>
          </header>
          <div className="relative space-y-4 overflow-y-auto overscroll-contain p-4 text-sm leading-relaxed sm:p-5">
            <Dialog.Description className="flex items-start gap-2.5 rounded-lg border border-warm/30 bg-warm-soft px-3 py-2.5 text-ink">
              <svg aria-hidden="true" className="mt-0.5 size-5 shrink-0 text-warm" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
                <path d="M12 2 3.5 5.5V11c0 5 3.5 8.5 8.5 11 5-2.5 8.5-6 8.5-11V5.5L12 2Z" />
                <path d="M12 7.5v5m0 3.5h.01" />
              </svg>
              <span>
                <strong className="mb-0.5 block font-semibold">CLI 预约需要你的 SSH 登录信息</strong>
                请在 <a className="font-semibold whitespace-nowrap text-accent underline underline-offset-2" href="/settings" target="_blank" rel="noopener noreferrer">账号与凭证 ↗</a> 确认已添加所在环境的 SSH 公钥。
                <strong className="inline-block font-semibold text-warm">请勿发送私钥。</strong>
              </span>
            </Dialog.Description>
            {gateways.length > 1 && (
              <label className="flex items-center gap-3">
                SSH 网关
                <Select className="min-w-0 flex-1" value={picked} onChange={(e) => setPicked(Number(e.target.value))}>
                  {gateways.map((gw, i) => <option key={`${gw.host}:${gw.port}`} value={i}>{gw.host}:{gw.port}</option>)}
                </Select>
              </label>
            )}
            {ssh ? (
              <section className="space-y-2 [&_code]:whitespace-normal [&_code]:[overflow-wrap:anywhere]">
                <p>用 CLI 可以查询多个节点的共同空闲时段、管理预约，并查看预约记录和 Credit 消耗。</p>
                <h3 className="font-semibold">运行以下命令，查看全部 CLI 指令和用法</h3>
                <CopyField key={ssh} value={`${ssh} help`} label="复制命令" />
              </section>
            ) : (
              <p className="rounded-lg bg-sunk p-4">当前没有可用的 SSH 命令行入口，请联系管理员确认网关配置。</p>
            )}
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
