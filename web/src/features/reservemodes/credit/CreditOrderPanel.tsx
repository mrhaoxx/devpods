import { useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { bookReservation, type CreditOrder, type CreditQuote, type PartialType, type ResourceType } from "./api";
import { keyOf, refOfKey } from "../../../data/cluster";
import { Button } from "../../../design/Button";
import { ConfirmDialog } from "../../../design/ConfirmDialog";
import { Field, Input, Notice, Select } from "../../../design/Form";
import { PartialFields, limitHint } from "./PartialFields";
import { fmtDay, resourceLabels } from "./lib";
import { CreditPurpose, credits, QuoteSummary, useCreditQuote, validCreditPurpose } from "./Credits";
import { clock, HOUR, periodText, price, type Hour, type Period } from "./creditSlots";

const requestID = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (n) => n.toString(16).padStart(2, "0")).join("");
const at = (time: number) => `${fmtDay(time)} ${clock(time)}`;
const resources: ResourceType[] = ["gpu", "cpu", "whole"];

type OrderReview = { order: CreditOrder & { purpose: string }; quote: CreditQuote };

function OrderSummary({ order, quote }: OrderReview) {
  const period = { start: Date.parse(order.start), end: Date.parse(order.end) };
  const nodes = order.targets.map(({ cluster, node }) =>
    node ? keyOf({ cluster, name: node }) : [cluster, "系统自动分配"].filter(Boolean).join(" · "),
  );
  return (
    <div className="space-y-4 text-ink">
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-5 gap-y-3 text-sm [&_dt]:text-muted">
        <dt>预约人</dt>
        <dd className="break-all">{order.user || "本人"}</dd>
        <dt>资源类型</dt>
        <dd className="font-medium">
          {resourceLabels[order.resourceType]}
          {order.quantity && ` × ${order.quantity}`}
        </dd>
        <dt>预约节点</dt>
        <dd className="flex flex-wrap items-center gap-1.5">
          {nodes.map((node) => (
            <span key={node} className="mono break-all rounded-md border border-line bg-paper px-2 py-1 text-xs">
              {node}
            </span>
          ))}
        </dd>
        <dt>预约时段</dt>
        <dd className="tabular-nums">
          {periodText(period)}
          <div className="mt-1 text-xs text-muted">
            北京时间 · {nodes.length} 台 × {(period.end - period.start) / HOUR} 小时
          </div>
        </dd>
        <dt>预约用途</dt>
        <dd className="break-words">{order.purpose}</dd>
      </dl>
      <QuoteSummary quote={quote} error={null} forUser={order.user} />
    </div>
  );
}

export function CreditOrderPanel({
  partialClusters,
  hours,
  period,
  change,
  selected,
  toggle,
  clear,
  type,
  hasGPU,
  setType,
  problem,
  canManage,
  setPending,
  onBooked,
}: {
  partialClusters?: string[];
  hours: Hour[];
  period: Period;
  change: (next: Period) => void;
  selected: string[];
  toggle: (key: string) => void;
  clear: () => void;
  type: ResourceType;
  hasGPU: boolean;
  setType: (v: ResourceType) => void;
  problem?: string;
  canManage: boolean;
  setPending: (pending: boolean) => void;
  onBooked: (summary: string) => void;
}) {
  const qc = useQueryClient();
  const partial = !!partialClusters;
  const [cluster, setCluster] = useState<string>();
  const target = cluster ?? partialClusters?.[0];
  const [kind, setKind] = useState<PartialType>(hasGPU ? "partial-gpu" : "partial-cpu");
  const [quantity, setQuantity] = useState(hasGPU ? 1 : 4);
  const [purpose, setPurpose] = useState("");
  const [user, setUser] = useState("");
  const { start, end } = period;
  const slots = hours.filter((h) => h.time >= start && h.time < end);
  const duration = (end - start) / HOUR;
  const last = hours[hours.length - 1]?.time + HOUR;
  const inWindow = start >= hours[0]?.time && end <= last && duration > 0;
  const error = !inWindow
    ? "所选时段已过，请重新选择开始时间。"
    : partial && (target == null || !partialClusters.includes(target))
      ? "请选择可预约的集群。"
      : problem;
  const count = partial ? 1 : selected.length;
  const order =
    count > 0 && !error
      ? {
          targets: partial
            ? [{ cluster: target, node: "" }]
            : selected.map((key) => {
                const { cluster, name } = refOfKey(key);
                return { cluster, node: name };
              }),
          resourceType: partial ? kind : type,
          ...(partial ? { quantity } : {}),
          start: new Date(start).toISOString(),
          end: new Date(end).toISOString(),
          ...(canManage && user.trim() ? { user: user.trim() } : {}),
          purpose: purpose.trim(),
        }
      : undefined;
  const quote = useCreditQuote(order);
  const [review, setReview] = useState<OrderReview>();
  const orderKey = JSON.stringify(order);
  // The server will revalidate the original quote and cap the debit at its price.
  const latest = quote.data;
  const cheaper =
    review?.quote.prorated &&
    latest?.prorated &&
    latest.costUnits < review.quote.costUnits &&
    latest.channel === review.quote.channel &&
    latest.balanceUnits === review.quote.balanceUnits;
  const changed = review && (orderKey !== JSON.stringify(review.order) || (!cheaper && latest?.quoteId !== review.quote.quoteId));
  const retry = useRef<{ key: string; id: string }>();
  const submit = useMutation({
    mutationFn: bookReservation,
    onMutate: () => setPending(true),
    onSuccess: (result, sent) => {
      retry.current = undefined;
      setUser("");
      setPurpose("");
      const booked = { start: Date.parse(sent.start), end: Date.parse(sent.end) };
      if (sent.quantity) {
        const b = result.items[0];
        const memory = b.memoryMiB == null ? "" : ` · ${b.memoryMiB} MiB 内存`;
        onBooked(`已分配 ${keyOf({ cluster: b.cluster, name: b.node })} · ${b.gpu} 张 GPU · ${b.cpu} 核 CPU${memory} · ${periodText(booked)}`);
        return;
      }
      onBooked(`已预约 ${result.items.length} 台 · ${resourceLabels[sent.resourceType]} · ${periodText(booked)}`);
    },
    onSettled: () => {
      setPending(false);
      void qc.invalidateQueries({ queryKey: ["reservations"] });
      void qc.invalidateQueries({ queryKey: ["node-choices"] });
    },
  });
  const ready =
    !!order && validCreditPurpose(order.purpose) && !!quote.data?.quoteId && !quote.isError && !quote.isFetching && !submit.isPending;
  const moveStart = (time: number) => change({ start: time, end: Math.min(last, time + duration * HOUR) });
  const units = order && latest ? latest.costUnits / count : slots.reduce((sum, h) => sum + price(h, type), 0);
  return (
    <form
      id="credit-order"
      className="min-w-0 rounded-xl border border-line bg-surface p-4 text-xs lg:sticky lg:top-3"
      aria-label="本次预约"
      onSubmit={(event) => {
        event.preventDefault();
        if (!review && order && ready && quote.data) setReview({ order, quote: quote.data });
      }}
    >
      <div className="mb-3 flex items-center justify-between">
        <h2 className="text-sm font-semibold">{partial ? "部分预约" : "本次预约"}</h2>
        <span className="text-[11px] text-muted">
          {slots[0]?.remaining ? "含当前小时折算 · Credit" : partial ? "北京时间 · 整小时" : "每台单价 · Credit / 时"}
        </span>
      </div>
      <fieldset disabled={submit.isPending} className="min-w-0 space-y-3.5">
        {partial ? (
          <>
            <Field label="预约集群">
              <Select aria-label="预约集群" value={target ?? ""} onChange={(e) => setCluster(e.target.value)}>
                {partialClusters.map((name) => (
                  <option key={name} value={name}>
                    {name || "默认集群"}
                  </option>
                ))}
              </Select>
            </Field>
            <PartialFields
              kind={kind}
              quantity={quantity}
              onChange={(k, n) => {
                setKind(k);
                setQuantity(n);
              }}
            />
            <div className="space-y-1 rounded-lg bg-accent-soft p-3 leading-relaxed">
              <p>系统为整个时段分配同一节点。跨集群同时只能有一份部分预约，开始后只能提前释放。</p>
              <p>{limitHint}</p>
            </div>
          </>
        ) : (
          <>
            <fieldset className="flex gap-1.5">
              <legend className="sr-only">预约资源</legend>
              {resources
                .filter((v) => hasGPU || v === "cpu")
                .map((v) => {
                  const rate = slots.length ? price(slots[0], v) : undefined;
                  const variable = slots.some((h) => price(h, v) !== rate);
                  return (
                    <label
                      key={v}
                      className={`flex flex-1 cursor-pointer flex-col items-center gap-0.5 rounded-lg border px-1 py-2 focus-within:ring-2 focus-within:ring-accent ${type === v ? "border-accent bg-accent-soft text-accent" : "border-line hover:bg-sunk"}`}
                    >
                      <input
                        type="radio"
                        name="resource"
                        aria-label={resourceLabels[v]}
                        value={v}
                        className="sr-only"
                        checked={type === v}
                        onChange={() => setType(v)}
                      />
                      <span className="font-semibold">{resourceLabels[v]}</span>
                      <span className="text-[11px]">{variable ? "分时计价" : rate == null ? "—" : credits(rate)}</span>
                    </label>
                  );
                })}
            </fieldset>
            <div>
              <div className="mb-1.5 flex items-center justify-between">
                <span>
                  已选节点 <strong className="ml-1 text-accent">{selected.length}</strong>
                </span>
                {selected.length > 0 && (
                  <button type="button" onClick={clear} className="text-accent hover:underline">
                    清空
                  </button>
                )}
              </div>
              {selected.length ? (
                <div className="relative flex max-h-24 flex-wrap gap-1 overflow-y-auto">
                  {selected.map((k) => (
                    <button
                      key={k}
                      type="button"
                      aria-label={`移除 ${k}`}
                      onClick={() => toggle(k)}
                      className="mono max-w-full truncate rounded-md border border-line bg-paper px-2 py-1 hover:border-accent"
                    >
                      {k} ×
                    </button>
                  ))}
                </div>
              ) : (
                <div className="rounded-md border border-dashed border-line-strong px-3 py-3 text-center text-muted">
                  点击时段或勾选节点，可跨集群多选
                </div>
              )}
            </div>
          </>
        )}
        <div className="grid grid-cols-2 gap-2">
          <Field label="开始">
            <Select aria-label="开始" className="!px-1 !text-xs" value={start} onChange={(e) => moveStart(Number(e.target.value))}>
              {!inWindow && (
                <option disabled value={start}>
                  重新选择
                </option>
              )}
              {hours.map((h) => (
                <option key={h.time} value={h.time}>
                  {at(h.time)}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="结束">
            <Select aria-label="结束" className="!px-1 !text-xs" value={end} onChange={(e) => change({ start, end: Number(e.target.value) })}>
              {hours
                .filter((h) => h.time >= start)
                .map(({ time }) => (
                  <option key={time} value={time + HOUR}>
                    {at(time + HOUR)}
                  </option>
                ))}
            </Select>
          </Field>
        </div>
        <div className="flex items-center gap-1.5">
          {[1, 2, 4, 8].map((n) => (
            <button
              key={n}
              type="button"
              aria-pressed={duration === n}
              disabled={start + n * HOUR > last}
              className="flex-1 rounded-md border border-line py-1 text-muted hover:border-accent disabled:opacity-40 aria-pressed:border-accent aria-pressed:bg-accent-soft aria-pressed:text-accent"
              onClick={() => change({ start, end: start + n * HOUR })}
            >
              {n} 小时
            </button>
          ))}
        </div>
        {canManage && (
          <Field label="为谁预约">
            <Input aria-label="为谁预约" placeholder="留空则为自己预约" value={user} onChange={(e) => setUser(e.target.value)} />
          </Field>
        )}
        <CreditPurpose value={purpose} onChange={setPurpose} />
        <div className="flex justify-between gap-1 border-t border-line pt-3 text-muted">
          <span>
            {count} 台 × {duration} 小时
          </span>
          {inWindow && !partial && <span>每台 {credits(units)} Credit</span>}
        </div>
        {error ? (
          <Notice>{error}</Notice>
        ) : order ? (
          <QuoteSummary quote={quote.data} error={quote.error} forUser={order.user} />
        ) : (
          <div className="flex items-center justify-between bg-paper px-3 py-3 text-muted">
            <span>预计扣除</span>
            <span className="text-sm font-semibold">— Credit</span>
          </div>
        )}
        {submit.error && retry.current?.key === orderKey && <Notice>{submit.error.message}</Notice>}
        <Button variant="primary" type="submit" size="md" disabled={!ready} className="!h-10 w-full">
          {submit.isPending ? "提交中…" : partial ? "确认部分预约" : selected.length ? `确认预约 · ${selected.length} 台` : "请选择节点"}
        </Button>
      </fieldset>
      {review && (
        <ConfirmDialog
          open
          wide
          title="确认预约订单"
          confirmLabel="确认提交"
          disabled={!ready || changed}
          onOpenChange={(open) => !open && setReview(undefined)}
          onConfirm={() => {
            if (!ready || changed) return;
            if (retry.current?.key !== orderKey) retry.current = { key: orderKey, id: requestID() };
            setReview(undefined);
            submit.mutate({ ...review.order, quoteId: review.quote.quoteId, requestId: retry.current.id });
          }}
        >
          {changed || error || quote.isError ? (
            <Notice>{error || quote.error?.message || "预约信息或报价已变化，请返回核对后重新确认。"}</Notice>
          ) : (
            <OrderSummary {...review} />
          )}
        </ConfirmDialog>
      )}
    </form>
  );
}
