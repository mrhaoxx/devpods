import * as Dialog from "@radix-ui/react-dialog";
import { useState } from "react";
import skill from "../../../../../skills/devpods-credit-booking/SKILL.md?raw";
import type { Me } from "../../../data/api";
import { CopyField, useCopied } from "../../../design/Copy";
import { Select } from "../../../design/Form";
import { gatewaysOf } from "../../settings/Cli";

const scenarios = [
  {
    question: "今晚哪些 H20 有空？",
    instructions: "运行 credit available --resource gpu --gpu-model H20 --hours 1 --json，按服务器时区筛选今晚，分集群、节点合并连续空档。",
  },
  {
    question: "两台 H20 整机最早何时能同时用 8 小时？",
    instructions: "运行 credit available --resource whole --gpu-model H20 --count 2 --hours 8 --json，列出两个不同节点、最早共同时段及预计总消耗（Credit = chargeUnits ÷ 512）。",
  },
  {
    question: "我本周有哪些预约？用了多少 Credit？",
    instructions: "用 credit rules --json 确认服务器时间和时区，分页查 credit history --json。列出本周预约，按交易时间汇总本周扣费、退款和净消耗（512 单位 = 1 Credit）。",
  },
];

function TerminalIcon() {
  return (
    <svg aria-hidden="true" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" strokeLinecap="round">
      <rect x="2" y="4" width="20" height="16" rx="2" />
      <path d="m6 9 3 3-3 3m6 0h5" />
    </svg>
  );
}

function BookingPrompt({ ssh, scenario }: { ssh: string; scenario: (typeof scenarios)[number] }) {
  const [copied, copy] = useCopied();
  const prompt = `${scenario.question}

仅查询，不要提交或修改预约。
先运行 ${ssh} help credit
沿用该 SSH 地址，${scenario.instructions}`;
  return (
    <section className="space-y-2 border-t border-accent/25 px-3 py-3">
      <h3 className="font-semibold">直接发给 AI 助手</h3>
      <p className="break-words whitespace-pre-wrap text-muted">{prompt}</p>
      <button
        type="button" onClick={() => copy(prompt)}
        className="inline-flex items-center gap-2 rounded-md bg-accent px-3 py-2 font-semibold text-surface hover:bg-accent-hi"
      >
        <svg aria-hidden="true" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8">
          <rect x="8" y="8" width="13" height="13" rx="2" /><path d="M16 5V4a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2v10a2 2 0 0 0 2 2h1" />
        </svg>
        {copied ? "已复制" : "复制提示词"}
      </button>
    </section>
  );
}

function BookingOptions({ ssh }: { ssh: string }) {
  const [selected, setSelected] = useState<(typeof scenarios)[number] | null>(null);
  // Personalize only in this browser. The shared template uses an SSH config alias.
  const markdown = skill.replaceAll("ssh devpod", () => ssh);
  return (
    <>
      <section className="space-y-2 [&_code]:whitespace-normal [&_code]:[overflow-wrap:anywhere]">
        <h3 className="font-semibold">运行以下命令，查看全部 CLI 指令和用法</h3>
        <CopyField key={ssh} value={`${ssh} help`} label="复制命令" />
      </section>
      <section className="grid gap-1.5">
        <h3 className="font-semibold">常用提示词</h3>
        {scenarios.map((item) => {
          const open = selected === item;
          return (
            <div key={item.question} className={`rounded-md border ${open ? "border-accent" : "border-line"}`}>
              <button
                type="button"
                aria-expanded={open}
                onClick={() => setSelected(open ? null : item)}
                className={`flex w-full cursor-pointer items-center justify-between gap-2 px-3 py-2 text-left ${
                  open ? "rounded-t-md bg-accent-soft text-accent" : "rounded-md hover:bg-sunk"
                }`}
              >
                {item.question}
                <svg aria-hidden="true" className={`size-4 shrink-0 ${open ? "rotate-180" : "text-muted"}`} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                  <path d="m6 9 6 6 6-6" />
                </svg>
              </button>
              {open && <BookingPrompt key={ssh} ssh={ssh} scenario={item} />}
            </div>
          );
        })}
      </section>
      <section className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line p-4">
        <div className="min-w-0 flex-1 basis-52 space-y-1">
          <h3 className="font-semibold">安装为 Skill</h3>
          <p className="text-muted">把 SKILL.md 发给 AI 助手，安装为 devpods-credit-booking，以后可直接使用。</p>
        </div>
        <a
          href={`data:text/markdown;charset=utf-8,${encodeURIComponent(markdown)}`} download="SKILL.md"
          className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 py-2 font-semibold text-accent hover:bg-accent-soft"
        >
          <svg aria-hidden="true" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
            <path d="M12 3v12m-5-5 5 5 5-5M4 15v4a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-4" />
          </svg>
          下载 Skill
        </a>
      </section>
    </>
  );
}

export function CreditSkill({ me }: { me: Me }) {
  const [picked, setPicked] = useState(0);
  const gateways = me.cli ? gatewaysOf(me) : [];
  const gateway = gateways[picked] ?? gateways[0];
  const login = `${me.user}+${me.cli}${gateway?.suffix ? `+${gateway.suffix}` : ""}`;
  const port = gateway?.port || 22;
  // These values become executable command text in the user's prompt.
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
            {ssh ? <BookingOptions ssh={ssh} /> : (
              <p className="rounded-lg bg-sunk p-4">当前没有可用的 SSH 命令行入口，请联系管理员确认网关配置。</p>
            )}
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
