import * as Dialog from "@radix-ui/react-dialog";
import { useState } from "react";
import skill from "../../../../../skills/devpods-credit-booking/SKILL.md?raw";
import type { Me } from "../../../data/api";
import { useCopied } from "../../../design/Copy";
import { Select } from "../../../design/Form";
import { gatewaysOf } from "../../settings/Cli";

const scenarios = [
  {
    question: "帮我看看今晚有哪些空闲的 H20。",
    instructions: "用 credit available --resource gpu --gpu-model H20 --hours 1 --json 查询，按服务器时区筛选今晚的结果。按节点合并连续时段，列出集群、节点和可预约时间。",
  },
  {
    question: "我需要两台 H20，整机，能同时用 8 小时，最近的可预约时间是什么时候？",
    instructions: "用 credit available --resource whole --gpu-model H20 --count 2 --hours 8 --json 查询。给出最早的共同可预约时段、两台不同的节点和预计总扣费（将 chargeUnits 除以 512 换算为 Credit）。",
  },
  {
    question: "查一下我本周的预约记录和 Credit 消耗。",
    instructions: "用 credit rules --json 确认服务器时间和时区，分页查询 credit history --json。列出本周的预约，按交易时间汇总本周扣费、退款和净消耗（512 单位 = 1 Credit）。",
  },
];

function Sparkles() {
  return (
    <svg aria-hidden="true" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" strokeLinecap="round">
      <path d="M10 4l2.2 6.8L19 13l-6.8 2.2L10 22l-2.2-6.8L1 13l6.8-2.2L10 4Z M19 2v6m-3-3h6" />
    </svg>
  );
}

function BookingPrompt({ prompt }: { prompt: string }) {
  const [copied, copy] = useCopied();
  return (
    <section className="space-y-3 rounded-lg border border-line bg-sunk p-4">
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
  const [scenario, setScenario] = useState(scenarios[0]);
  const prompt = `${scenario.question}

请通过 DevPods SSH CLI 查询，先运行以下命令查看用法：
${ssh} help credit

沿用这个 SSH 地址，${scenario.instructions}仅查询，不要提交或修改预约。`;
  // Personalize only in this browser. The shared template uses an SSH config alias.
  const markdown = skill.replaceAll("ssh devpod", () => ssh);
  return (
    <>
      <fieldset className="grid gap-1.5">
        <legend className="mb-2 font-semibold">试试这样问</legend>
        {scenarios.map((item) => (
          <label
            key={item.question}
            className={`flex cursor-pointer items-start gap-2.5 rounded-md border px-3 py-2 ${
              item === scenario ? "border-accent bg-accent-soft text-accent" : "border-line hover:bg-sunk"
            }`}
          >
            <input
              type="radio" name="booking-scenario" className="mt-1 size-4 shrink-0 accent-accent"
              checked={item === scenario} onChange={() => setScenario(item)}
            />
            {item.question}
          </label>
        ))}
      </fieldset>
      <BookingPrompt key={prompt} prompt={prompt} />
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
      <Dialog.Trigger className="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-sm font-semibold whitespace-nowrap text-accent hover:bg-accent-soft">
        <Sparkles />
        AI 预约
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-40 bg-black/30" />
        <Dialog.Content className="fixed top-1/2 left-1/2 z-50 flex max-h-[90dvh] w-[min(94vw,600px)] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-line bg-surface shadow-xl">
          <header className="flex items-center justify-between border-b border-line px-5 py-3">
            <Dialog.Title className="flex items-center gap-2 text-base font-semibold"><Sparkles /> AI 预约</Dialog.Title>
            <Dialog.Close className="rounded-md border border-line-strong px-2.5 py-1 text-xs hover:bg-sunk">关闭</Dialog.Close>
          </header>
          <div className="relative space-y-4 overflow-y-auto overscroll-contain p-4 text-sm leading-relaxed sm:p-5">
            <Dialog.Description className="text-muted">
              本预约方式需要使用你的 SSH 登录信息。请在
              <a className="font-medium text-accent hover:underline" href="/settings" target="_blank" rel="noopener noreferrer">账号与凭证 ↗</a>
              确认已添加 AI 助手所在环境的 SSH 公钥。请勿发送私钥。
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
