import * as Dialog from "@radix-ui/react-dialog";
import { useCopied } from "../../../design/Copy";

const examples = [
  "帮我看看今晚有哪些空闲的 GPU 机器。",
  "帮我预约明天上午 10 点到 12 点的两台整机，用于模型训练。",
  "查一下我的 Credit 余额和预约记录。",
];

function CopyRow({ text }: { text: string }) {
  const [copied, copy] = useCopied();
  return (
    <div className="flex items-center justify-between gap-3 px-3 py-2">
      <span className="min-w-0 break-words">{text}</span>
      <button type="button" className="shrink-0 text-xs font-medium text-accent hover:underline" onClick={() => copy(text)}>
        {copied ? "已复制" : "复制"}
      </button>
    </div>
  );
}

function DownloadIcon() {
  return (
    <svg aria-hidden="true" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M12 3v12m-5-5 5 5 5-5M4 15v4a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-4" />
    </svg>
  );
}

export function CreditSkill() {
  return (
    <Dialog.Root>
      <Dialog.Trigger className="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-sm font-semibold whitespace-nowrap text-accent hover:bg-accent-soft">
        <DownloadIcon />
        预约 Skill
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-40 bg-black/30" />
        <Dialog.Content className="fixed top-1/2 left-1/2 z-50 flex max-h-[90dvh] w-[min(94vw,620px)] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-line bg-surface shadow-xl">
          <header className="flex items-center justify-between border-b border-line px-5 py-3">
            <Dialog.Title className="text-base font-semibold">预约 Skill</Dialog.Title>
            <Dialog.Close className="rounded-md border border-line-strong px-2.5 py-1 text-xs hover:bg-sunk">关闭</Dialog.Close>
          </header>
          <div className="relative space-y-5 overflow-y-auto overscroll-contain p-4 text-sm leading-relaxed sm:p-5">
            <Dialog.Description className="text-muted">
              让 AI 助手查找空闲节点、查询 Credit 余额，或帮你预约 GPU、CPU 和整机。也可以改期、取消预约或提前释放资源。
            </Dialog.Description>
            <section className="space-y-2">
              <h3 className="font-semibold">1. 下载并安装 Skill</h3>
              <a
                href="/skills/download/devpods-credit-booking.zip"
                download
                className="inline-flex max-w-full items-center gap-2 rounded-md bg-accent px-3 py-2 font-medium text-surface hover:bg-accent-hi"
              >
                <DownloadIcon />
                下载 devpods-credit-booking.zip
              </a>
              <p>把压缩包发给 AI 助手，并附上这句话。运行 Skill 需要 Python 3。</p>
              <div className="rounded-md bg-sunk">
                <CopyRow text="帮我安装压缩包里的 devpods-credit-booking Skill。" />
              </div>
            </section>
            <section className="space-y-2">
              <h3 className="font-semibold">2. 创建个人访问令牌</h3>
              <p>
                前往 <a className="font-medium text-accent hover:underline" href="/settings" target="_blank" rel="noopener noreferrer">账号与凭证 ↗</a>
                ，在「访问令牌」中创建令牌。保留对所有 DevPod 的访问范围。
              </p>
              <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs sm:text-sm">
                <dt className="mono">devpods:read</dt><dd className="text-muted">查询节点</dd>
                <dt className="mono">reservations:read</dt><dd className="text-muted">查询预约和余额</dd>
                <dt className="mono">reservations:write</dt><dd className="text-muted">报价、提交和修改预约时勾选</dd>
              </dl>
            </section>
            <section className="space-y-2">
              <h3 className="font-semibold">3. 配置并开始使用</h3>
              <p>在 AI 助手的运行环境中，将个人令牌保存为 <code>DEVPOD_TOKEN</code>，将 <code>DEVPOD_URL</code> 设为以下服务地址。</p>
              <div className="rounded-md bg-sunk">
                <CopyRow text={window.location.origin} />
              </div>
              <p className="pt-1 font-medium">试试这样问</p>
              <div className="divide-y divide-line rounded-md border border-line">
                {examples.map((text) => <CopyRow key={text} text={text} />)}
              </div>
            </section>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
