import * as Dialog from "@radix-ui/react-dialog";
import type { ReservationRules } from "./api";
import { fmtSpan, resourceLabels } from "./lib";
import { credits } from "./Credits";

const hour = (h: number) => `${String(h).padStart(2, "0")}:00`;
const lead = (seconds: number) => (seconds % 3600 === 0 ? `${seconds / 3600} 小时` : fmtSpan(seconds * 1000));

function RefundTerms({ rules }: { rules: ReservationRules }) {
  const advance = lead(rules.creditFullRefundSeconds ?? 7200);
  const percent = Number(((rules.creditPartialRefundRatio ?? 0.75) * 100).toFixed(4));
  return (
    <>
      每台机器逐小时结算。距该小时开始至少 {advance}，返还该小时的全部实付额度。不足 {advance} 但尚未开始，返还 {percent}%。
      已开始的小时不退。返还的额度保留原到期日，已过期的部分不再恢复。
    </>
  );
}

function BookingWindows({ policy }: { policy: ReservationRules["creditPolicy"] }) {
  const start = policy && hour(policy.workingStart);
  const end = policy && hour(policy.workingEnd);
  const daily = policy && hour(policy.dailyOpen);
  return (
    <section className="space-y-2">
      <h3 className="font-semibold">什么时候能订？</h3>
      <p>系统根据余额自动选择预约方式。所选的每个小时都开放后才能提交，先到先得。</p>
      <div className="grid gap-3 sm:grid-cols-2">
        <div className="space-y-1.5 rounded-lg bg-accent-soft/60 p-3">
          <h4 className="font-semibold text-accent">优先预约 · 余额足够</h4>
          <p>
            预约成功后扣除整单费用。
            {policy && (
              <>
                每个时段通常提前 <span className="whitespace-nowrap">{lead(policy.priorityAdvanceSeconds)}</span> 开放。
              </>
            )}
          </p>
          {policy && (
            <>
              <p>周末还有以下开放时间，以较早者为准。</p>
              <ul className="text-[13px]">
                <li>
                  周四 {daily} 起可订至周六 {end}
                </li>
                <li>
                  周五 {daily} 起可订至周日 {end}
                </li>
                <li>
                  周六 {daily} 起可订至下周一 {start}
                </li>
              </ul>
            </>
          )}
        </div>
        <div className="space-y-1.5 rounded-lg bg-run-soft/60 p-3">
          <h4 className="font-semibold text-run">开放预约 · 余额不足</h4>
          <p>余额不足以支付整单时，预约成功后扣完剩余额度。余额为零也能订，不透支下周额度。</p>
          {policy && (
            <>
              <p>
                白天的每个时段提前 {lead(policy.openAdvanceSeconds)} 开放。每天 {daily} 开放以下时段。
              </p>
              <ul className="text-[13px]">
                <li>
                  周日至周四 · 当天 {end} 至次日 {start}
                </li>
                <li>
                  周五、周六 · 当天 {end} 至次日 {end}
                </li>
              </ul>
            </>
          )}
        </div>
      </div>
    </section>
  );
}

function Pricing({ rules }: { rules: ReservationRules }) {
  const policy = rules.creditPolicy;
  // Use the same per-hour prices as the schedule, including custom tariffs.
  const peak = rules.creditHours?.find((h) => h.working);
  const offPeak = rules.creditHours?.find((h) => h.working === false);
  return (
    <section className="space-y-2">
      <h3 className="font-semibold">Credit 怎么算？</h3>
      <p>
        {policy && (
          <>
            每周一 00:00 发放 {credits(policy.weeklyUnits)} Credit，每批有效 {policy.validityDays} 天。
          </>
        )}
        所有 Credit 集群共享余额，优先使用最早发放的额度。额度到期不影响已确认的预约。
      </p>
      <p>若首小时已开始，完整预约和部分预约均按剩余时间折算首小时费用。</p>
      {peak && offPeak && (
        <>
          <table className="w-full text-right text-[13px] [&_th]:font-medium [&_th]:px-2 [&_td]:px-2 [&_th]:py-1">
            <caption className="sr-only">每台机器每小时的 Credit 单价</caption>
            <thead className="bg-sunk text-muted">
              <tr>
                <th className="text-left">每台每小时</th>
                <th>白天</th>
                <th>夜间及周末</th>
              </tr>
            </thead>
            <tbody>
              {(["whole", "gpu", "cpu"] as const).map((kind) => (
                <tr key={kind} className="border-b border-line">
                  <th scope="row" className="text-left">
                    {resourceLabels[kind]}
                  </th>
                  <td>{credits(peak[`${kind}Units`])}</td>
                  <td>{credits(offPeak[`${kind}Units`])}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="text-[13px] text-muted">
            跨时段分别计费。例如，预约 2 台机器的 GPU，每台白天用 1 小时、夜间用 5 小时，原价共{" "}
            {credits(2 * (peak.gpuUnits + 5 * offPeak.gpuUnits))} Credit。
          </p>
        </>
      )}
    </section>
  );
}

export function CreditGuide({ rules }: { rules: ReservationRules }) {
  const policy = rules.creditPolicy;
  const start = policy && hour(policy.workingStart);
  const end = policy && hour(policy.workingEnd);
  return (
    <Dialog.Root>
      <Dialog.Trigger className="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-md bg-accent px-3 text-sm font-semibold whitespace-nowrap text-surface shadow-sm transition-colors hover:bg-accent-hi">
        <svg
          aria-hidden="true"
          width="18"
          height="18"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.8"
          strokeLinejoin="round"
        >
          <path d="M12 6C9 4 5 4 2 5v14c3-1 7-1 10 1 3-2 7-2 10-1V5c-3-1-7-1-10 1Zm0 0v14" />
        </svg>
        预约指南
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-40 bg-black/30" />
        <Dialog.Content
          aria-describedby={undefined}
          className="fixed top-1/2 left-1/2 z-50 flex max-h-[90dvh] w-[min(94vw,720px)] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-line bg-surface shadow-xl"
        >
          <header className="flex items-center gap-3 border-b border-line px-5 py-3">
            <Dialog.Title className="text-base font-semibold">预约指南</Dialog.Title>
            <span className="text-xs text-muted">北京时间</span>
            <Dialog.Close className="ml-auto rounded-md border border-line-strong px-2.5 py-1 text-xs hover:bg-sunk">关闭</Dialog.Close>
          </header>
          <div className="relative min-h-0 space-y-5 overflow-y-auto overscroll-contain p-4 text-sm leading-relaxed sm:p-5">
            <section className="space-y-2">
              <h3 className="font-semibold">怎么选时间和资源？</h3>
              <p>
                每格 1 小时，最少订 1 小时。点上半格订全部 GPU，点下半格订全部 CPU。两者可由不同用户同时预约。选择「整机」会占满整格。纯 CPU
                节点只能订 CPU。
              </p>
              {policy && (
                <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 [&_dt]:font-medium">
                  <dt>白天</dt>
                  <dd>
                    周一至周五 {start} 至 {end}
                  </dd>
                  <dt>夜间</dt>
                  <dd>
                    周一至周四 {end} 至次日 {start}
                  </dd>
                  <dt>周末</dt>
                  <dd>
                    周五 {end} 至下周一 {start}
                  </dd>
                </dl>
              )}
            </section>
            <section className="space-y-2">
              <h3 className="font-semibold">部分预约怎么用？</h3>
              <p>选集群、时间和资源数量，由系统分配一台节点。CPU 可订 4–32 核，每核每小时 1/512 Credit，不能申请 GPU。GPU 可订 1–4 张，每张每小时 1/8 Credit。夜间和周末同价。</p>
              <p>节点可分配的 CPU 和内存中有 {Number(((policy?.partialRatio ?? 0.8) * 100).toFixed(4))}% 用于部分预约。CPU 订单按所订核数占节点总核数的比例分配内存，GPU 订单按卡数占比分配可部分预约的 CPU 和内存。</p>
              <p>同一时间跨集群只能有一份部分预约，仍可对其他节点进行完整预约。</p>
            </section>
            <BookingWindows policy={policy} />
            <Pricing rules={rules} />
            <section className="space-y-2">
              <h3 className="font-semibold">计划有变，能退多少？</h3>
              <p>
                在「我的预约与额度」页面取消未开始的预约，或提前释放正在使用的机器。
                <RefundTerms rules={rules} />
                开放预约最多退回实际扣除的额度。
              </p>
            </section>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
