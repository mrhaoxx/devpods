import { useEffect, useState, type ReactNode } from "react";
import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { quoteReservation, type CreditAccount, type CreditOrder, type Reservation, type CreditQuote, type ResourceType } from "./api";
import { Badge } from "../../../design/Badge";
import { Button } from "../../../design/Button";
import { Field, Notice, Textarea } from "../../../design/Form";
import { fmtTime, resourceLabels } from "./lib";

// Round only for display. Keep all calculations in 1/512 Credit units.
// toFixed rounds ties away from zero for both charges and refunds.
export const credits = (units: number) => String(Number((units / 512).toFixed(3)));

const purposeLimit = 200;
export function validCreditPurpose(value: string) {
  const length = value.trim().length;
  return length > 0 && length <= purposeLimit;
}

export function CreditPurpose({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  return (
    <Field label="用途（必填）" hint={`最多 ${purposeLimit} 字`} error={value && !value.trim() ? "用途不能只有空格" : undefined}>
      <Textarea
        aria-label="用途"
        rows={3}
        className="resize-none"
        required
        maxLength={purposeLimit}
        placeholder="填写预约算力的具体用途"
        value={value}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.nativeEvent.isComposing) e.preventDefault();
        }}
        // Keep pasted text on one logical line while allowing visual wrapping.
        onChange={(e) => onChange(e.target.value.replace(/[\r\n\t\u2028\u2029]+/g, " "))}
      />
    </Field>
  );
}

const grantsByExpiry = (account: CreditAccount) =>
  [...(account.grants ?? [])].sort((a, b) => Date.parse(a.expiresAt) - Date.parse(b.expiresAt));

export function CreditSummary({
  clusters,
  account: q,
  children,
}: {
  clusters: string[];
  account: UseQueryResult<CreditAccount>;
  children?: ReactNode;
}) {
  if (!q.data) {
    if (q.isError)
      return (
        <Notice>
          无法加载机时额度，{q.error.message}{" "}
          <button className="underline" onClick={() => void q.refetch()}>
            重试
          </button>
        </Notice>
      );
    return <p className="text-xs text-muted">正在读取机时额度…</p>;
  }
  const { balanceUnits, weeklyUnits, totalUsedUnits } = q.data;
  const next = grantsByExpiry(q.data).find((g) => g.remainingUnits > 0);
  return (
    <section
      className="flex flex-wrap items-center gap-x-7 gap-y-3 rounded-xl border border-line bg-gradient-to-r from-accent-soft/60 via-surface to-surface px-5 py-4 text-xs"
      aria-label="机时额度"
    >
      <div className="flex items-center gap-3">
        <div className="grid size-10 place-items-center rounded-xl bg-accent text-white">
          <svg
            aria-hidden="true"
            width="23"
            height="23"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.7"
            strokeLinejoin="round"
          >
            <path d="M19 8V5a1 1 0 0 0-1.2-1L5 6.3A2.5 2.5 0 0 0 3 9v9a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-8a2 2 0 0 0-2-2H4" />
            <path d="M21 12h-4a2 2 0 0 0 0 4h4" />
          </svg>
        </div>
        <div>
          <div className="text-muted">可用额度</div>
          <span className="mono text-2xl font-semibold tracking-tight text-accent">{credits(balanceUnits)}</span> Credit
        </div>
      </div>
      <div className="sm:border-l sm:border-line sm:pl-7" title="历次预约实际扣费减去已返还的额度">
        <div className="text-muted">累计已使用</div>
        <span className="mono text-xl font-semibold">{totalUsedUnits == null ? "—" : credits(totalUsedUnits)}</span>
        {totalUsedUnits != null && " Credit"}
      </div>
      <div className="min-w-0 flex-1 basis-48 space-y-1">
        <div className="break-words">
          每周发放 {credits(weeklyUnits)} Credit{clusters.length > 0 && <span className="text-muted"> · {clusters.join("、")} 共享</span>}
        </div>
        {next && (
          <div className="text-muted">
            {credits(next.remainingUnits)} Credit 将于 {fmtTime(next.expiresAt).slice(0, 11)} 到期
          </div>
        )}
        {q.isError && <div className="text-warm">额度更新失败，显示上次余额</div>}
      </div>
      {children}
    </section>
  );
}

export const creditPageSize = 5;

export function Pager({
  label = "翻页", page, hasNext, previous, next,
}: {
  label?: string;
  page: number;
  hasNext: boolean;
  previous: () => void;
  next: () => void;
}) {
  if (page === 1 && !hasNext) return null;
  return (
    <nav aria-label={label} className="flex items-center justify-center gap-3 border-t border-line p-3">
      <Button disabled={page === 1} onClick={previous}>上一页</Button>
      <span className="text-xs text-muted" aria-live="polite">第 {page} 页</span>
      <Button disabled={!hasNext} onClick={next}>下一页</Button>
    </nav>
  );
}

export function CreditGrants({ account }: { account: CreditAccount }) {
  const [selectedPage, setPage] = useState(1);
  const grants = grantsByExpiry(account);
  const page = Math.min(selectedPage, Math.max(1, Math.ceil(grants.length / creditPageSize)));
  const start = (page - 1) * creditPageSize;
  const rows = grants.slice(start, start + creditPageSize);
  return (
    <section aria-label="Credit 详情" className="overflow-hidden rounded-xl border border-line bg-surface text-xs">
      <h2 className="flex min-h-12 items-center border-b border-line px-4 text-sm font-semibold">Credit 详情</h2>
      <div className="p-4">
        <p className="text-muted">优先使用先到期的额度。取消预约后按原批次返还，已过期的部分不再恢复。</p>
        {grants.length === 0 ? (
          <p className="mt-3 text-muted">暂无有效额度</p>
        ) : (
          <div className="relative mt-3 overflow-x-auto">
            <table aria-label="Credit 详情" className="w-full text-left">
              <thead className="bg-paper text-muted">
                <tr>
                  <th className="px-2 py-2 font-medium">发放时间</th>
                  <th className="px-2 py-2 font-medium">到期时间</th>
                  <th className="px-2 py-2 text-right font-medium">剩余 Credit</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((g) => (
                  <tr key={g.issuedAt} className="border-b border-line last:border-none">
                    <td className="px-2 py-2">{fmtTime(g.issuedAt)}</td>
                    <td className="px-2 py-2">{fmtTime(g.expiresAt)}</td>
                    <td className="mono px-2 py-2 text-right">{credits(g.remainingUnits)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      <Pager
        label="Credit 详情翻页"
        page={page}
        hasNext={start + creditPageSize < grants.length}
        previous={() => setPage(page - 1)}
        next={() => setPage(page + 1)}
      />
    </section>
  );
}

export function BookingLedger({ booking, account }: { booking: Reservation; account?: CreditAccount }) {
  if (!booking.mine || !booking.bookingId) return null;
  // The calendar carries no private ledger. Account entries are newest first;
  // reverse them so a charge precedes a refund even within the same second.
  const entries = booking.entries ?? account?.entries?.filter((e) =>
    e.bookingId === booking.bookingId && (e.cluster ?? "") === (booking.cluster ?? "") && e.node === booking.node
  ).reverse();
  return (
    <section aria-label="收支明细" className="border-t border-line pt-3 text-xs">
      <h3 className="mb-1 font-semibold">收支明细</h3>
      {!entries?.length ? (
        <p className="text-muted">暂无收支记录</p>
      ) : (
        <ol className="divide-y divide-line">
          {entries.map((e, i) => (
            <li key={i} className="flex flex-wrap items-center gap-x-3 gap-y-1 py-1.5">
              <time className="text-muted" dateTime={e.at}>{fmtTime(e.at)}</time>
              <span>{e.reason === "refund" ? "退款" : "扣费"}</span>
              <span className={`mono ml-auto font-medium ${e.deltaUnits > 0 ? "text-run" : ""}`}>
                {e.deltaUnits > 0 ? "+" : ""}{credits(e.deltaUnits)} Credit
              </span>
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}

export function CreditResource({
  value,
  onChange,
  cpuOnly,
}: {
  value: ResourceType;
  onChange: (v: ResourceType) => void;
  cpuOnly: boolean;
}) {
  const options: ResourceType[] = cpuOnly ? ["cpu"] : ["gpu", "cpu", "whole"];
  return (
    <fieldset className="space-y-1">
      <legend className="mb-1 text-xs font-medium">预约资源</legend>
      <div className="flex gap-1.5 text-xs">
        {options.map((v) => (
          <label
            key={v}
            className={`flex flex-1 cursor-pointer items-center justify-center gap-1 rounded-md border px-1 py-1.5 focus-within:ring-2 focus-within:ring-accent ${v === value ? "border-accent bg-accent-soft text-accent" : "border-line text-muted hover:bg-sunk"}`}
          >
            <input type="radio" name="resource" value={v} checked={v === value} className="sr-only" onChange={() => onChange(v)} />
            {resourceLabels[v]}
          </label>
        ))}
      </div>
      <p className="text-[11px] text-muted">
        {cpuOnly ? "所选节点包含纯 CPU 机器，只能预约 CPU。" : "GPU only 和 CPU only 可在同一时段分别预约，整机同时占用两类资源。"}
      </p>
    </fieldset>
  );
}

// A changed input immediately invalidates the quote, even during the short debounce.
// A late response can only populate the cache entry for its original request.
export function useCreditQuote(order?: CreditOrder) {
  const key = JSON.stringify(order);
  const [settled, setSettled] = useState(key);
  useEffect(() => {
    const id = setTimeout(() => setSettled(key), 180);
    return () => clearTimeout(id);
  }, [key]);
  return useQuery({
    queryKey: ["reservations", "quote", key],
    queryFn: () => quoteReservation(order!),
    enabled: !!order && key === settled,
    gcTime: 0,
    retry: false,
    refetchInterval: 30_000,
  });
}

export function QuoteSummary({
  quote,
  error,
  forUser,
  edit,
}: {
  quote?: CreditQuote;
  error: Error | null;
  forUser?: string;
  edit?: boolean;
}) {
  if (error) return <Notice>{error.message}</Notice>;
  if (!quote) return <p className="text-xs text-muted">正在核对可用时段和额度…</p>;
  const { costUnits, chargeUnits = 0, refundUnits = 0, balanceUnits, channel } = quote;
  if (balanceUnits == null) return <Notice tone="idle">原价 {credits(costUnits)} Credit，按预约人的余额结算。</Notice>;
  return (
    <div aria-live="polite" className="space-y-1.5 rounded-md border border-line bg-sunk p-3 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-1">
        <span className="break-all">
          {forUser ? `${forUser} 的额度` : "当前余额"} · {credits(balanceUnits)} Credit
        </span>
        <Badge tone={channel === "open" ? "warm" : "accent"}>{channel === "open" ? "开放预约" : "优先预约"}</Badge>
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-1 [&_dd]:text-right [&_dd]:tabular-nums">
        <dt>{edit ? "新增资源原价" : "订单原价"}</dt>
        <dd>{credits(costUnits)} Credit</dd>
        {edit && (
          <>
            <dt>预计返还</dt>
            <dd>{credits(refundUnits)} Credit</dd>
          </>
        )}
        <dt>本次扣除</dt>
        <dd>{credits(chargeUnits)} Credit</dd>
        <dt className="font-medium">预计余额</dt>
        <dd className="font-medium">{credits(balanceUnits + refundUnits - chargeUnits)} Credit</dd>
      </dl>
      {quote.prorated && <p className="text-muted">当前小时按提交时的剩余时间计费，实际扣除可能更少。</p>}
      {channel === "open" && costUnits > chargeUnits && (
        <p className="text-warm">余额不足，开放预约将扣除剩余额度。取消或提前释放最多返还实际扣费。</p>
      )}
    </div>
  );
}
