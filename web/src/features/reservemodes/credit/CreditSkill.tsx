import * as Dialog from "@radix-ui/react-dialog";
import { type ReactNode, useState } from "react";
import type { Me } from "../../../data/api";
import { useCopied } from "../../../design/Copy";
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

function BookingIllustration() {
  return (
    <svg aria-hidden="true" className="w-14 sm:w-16" viewBox="0 0 64 48" fill="none" strokeLinecap="round" strokeLinejoin="round">
      <g transform="rotate(-6 25 22)">
        <rect x="3" y="5" width="47" height="35" rx="6" fill="#1666ce" />
        <path d="M3 15h47" stroke="#fff" strokeOpacity=".35" />
        <path d="M10 10h.1m5 0h.1m5 0h.1" stroke="#fff" strokeWidth="2.5" />
        <path d="m12 22 5 5-5 5m10-1h7" stroke="#fff" strokeWidth="2.5" />
      </g>
      <g stroke="#1666ce" strokeWidth="2">
        <rect x="36" y="20" width="25" height="24" rx="5" fill="#fff" />
        <path d="M36 28h25M43 18v5m11-5v5m-10 12 3 3 6-6" />
      </g>
    </svg>
  );
}

function GuideStep({ children }: { children: ReactNode }) {
  return (
    <li className="relative pl-9 after:absolute after:top-8 after:-bottom-4 after:left-[11px] after:w-0.5 after:bg-accent/20 last:after:hidden sm:pl-11">
      <span
        aria-hidden="true"
        className="absolute top-0 left-0 grid size-6 place-items-center rounded-full bg-accent font-semibold text-surface before:content-[counter(list-item)]"
      />
      {children}
    </li>
  );
}

function HelpCommand({ command }: { command: string }) {
  const [copied, copy] = useCopied();
  return (
    <div className="mt-3 flex flex-col gap-3 rounded-xl border border-line bg-paper p-3 max-[360px]:-ml-9 min-[560px]:flex-row min-[560px]:items-center">
      <code className="min-w-0 flex-1 text-[13px] leading-5 wrap-anywhere select-all max-[360px]:text-xs">{command}</code>
      <button
        type="button"
        className="inline-flex h-9 shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-lg bg-accent px-3 text-xs font-semibold text-surface shadow-sm hover:bg-accent-hi"
        onClick={() => copy(command)}
      >
        <svg aria-hidden="true" className="size-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
          {copied ? <path d="m4 12 5 5L20 6" /> : (
            <>
              <rect x="8" y="8" width="13" height="13" rx="2.5" />
              <path d="M15 5V4a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h1" />
            </>
          )}
        </svg>
        {copied ? "已复制" : "复制命令"}
      </button>
    </div>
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
        <Dialog.Content className="fixed top-1/2 left-1/2 z-50 flex max-h-[90dvh] w-[min(94vw,660px)] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-2xl border border-line bg-surface shadow-xl">
          <header className="flex items-center justify-between bg-linear-to-r from-accent/10 to-accent/2 px-4 py-4 sm:px-7 sm:py-5">
            <Dialog.Title className="flex items-center gap-3 text-xl font-semibold">
              <BookingIllustration /> CLI 预约
            </Dialog.Title>
            <Dialog.Close className="cursor-pointer rounded-lg border border-line bg-surface px-3 py-1.5 text-sm text-muted hover:bg-paper hover:text-ink">关闭</Dialog.Close>
          </header>
          <div className="relative overflow-y-auto overscroll-contain p-4 text-sm leading-6 sm:p-7">
            <ol className="space-y-6">
              <GuideStep>
                <Dialog.Description>
                  <strong className="mb-1.5 block text-base font-semibold text-balance max-[360px]:text-[15px]">CLI 预约需要你的 SSH 登录信息</strong>
                  <span className="text-pretty text-muted">
                    请在 <a className="font-semibold whitespace-nowrap text-accent underline underline-offset-4" href="/settings" target="_blank" rel="noopener noreferrer">账号与凭证 ↗</a> 确认已添加所在环境的 SSH 公钥。
                    <strong className="inline-block font-semibold text-ink">请勿发送私钥。</strong>
                  </span>
                </Dialog.Description>
                {gateways.length > 1 && (
                  <label className="mt-3 flex items-center gap-3">
                    SSH 网关
                    <Select className="min-w-0 flex-1" value={picked} onChange={(e) => setPicked(Number(e.target.value))}>
                      {gateways.map((gw, i) => <option key={`${gw.host}:${gw.port}`} value={i}>{gw.host}:{gw.port}</option>)}
                    </Select>
                  </label>
                )}
              </GuideStep>
              <GuideStep>
                {ssh ? (
                  <>
                    <p className="text-muted">用 CLI 可以查询多个节点的共同空闲时段、管理预约，并查看预约记录和 Credit 消耗。</p>
                    <h3 className="mt-2 text-base font-semibold text-balance max-[360px]:text-[15px]">运行以下命令，查看全部 CLI 指令和用法</h3>
                    <HelpCommand key={ssh} command={`${ssh} help`} />
                  </>
                ) : (
                  <p>当前没有可用的 SSH 命令行入口，请联系管理员确认网关配置。</p>
                )}
              </GuideStep>
            </ol>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
