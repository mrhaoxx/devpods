import { useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { bookReservation, type ResourceType } from "../../data/api";
import { refOfKey } from "../../data/cluster";
import { Button } from "../../design/Button";
import { Field, Input, Notice, Select } from "../../design/Form";
import { fmtDay, resourceLabels } from "../../lib/reservations";
import { CreditPurpose, credits, QuoteSummary, useCreditQuote, validCreditPurpose } from "./Credits";
import { clock, HOUR, periodText, price, type Hour, type Period } from "./creditSlots";

const requestID = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (n) => n.toString(16).padStart(2, "0")).join("");
const at = (time: number) => `${fmtDay(time)} ${clock(time)}`;
const resources: ResourceType[] = ["gpu", "cpu", "whole"];

export function CreditOrderPanel({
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
  const [purpose, setPurpose] = useState("");
  const [user, setUser] = useState("");
  const { start, end } = period;
  const slots = hours.filter((h) => h.time >= start && h.time < end);
  const duration = (end - start) / HOUR;
  const last = hours[hours.length - 1]?.time + HOUR;
  const inWindow = start >= hours[0]?.time && end <= last && duration > 0;
  const error = !inWindow ? "所选时段已过，请重新选择开始时间。" : problem;
  const order =
    selected.length && !error
      ? {
          targets: selected.map((key) => {
            const { cluster, name } = refOfKey(key);
            return { cluster, node: name };
          }),
          resourceType: type,
          start: new Date(start).toISOString(),
          end: new Date(end).toISOString(),
          ...(canManage && user.trim() ? { user: user.trim() } : {}),
          purpose: purpose.trim(),
        }
      : undefined;
  const quote = useCreditQuote(order);
  const retry = useRef<{ key: string; id: string }>();
  const submit = useMutation({
    mutationFn: bookReservation,
    onMutate: () => setPending(true),
    onSuccess: (result, sent) => {
      retry.current = undefined;
      setUser("");
      setPurpose("");
      onBooked(`已预约 ${result.items.length} 台 · ${resourceLabels[sent.resourceType]} · ${periodText(period)}`);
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
  const units = slots.reduce((sum, h) => sum + price(h, type), 0);
  return (
    <form
      id="credit-order"
      className="min-w-0 rounded-xl border border-line bg-surface p-4 text-xs lg:sticky lg:top-3"
      aria-label="本次预约"
      onSubmit={(event) => {
        event.preventDefault();
        if (!order || !ready || !quote.data) return;
        const key = JSON.stringify(order);
        if (retry.current?.key !== key) retry.current = { key, id: requestID() };
        submit.mutate({ ...order, quoteId: quote.data.quoteId, requestId: retry.current.id });
      }}
    >
      <div className="mb-3 flex items-center justify-between">
        <h2 className="text-sm font-semibold">本次预约</h2>
        <span className="text-[11px] text-muted">每台单价 · Credit / 时</span>
      </div>
      <fieldset disabled={submit.isPending} className="min-w-0 space-y-3.5">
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
            <Select
              aria-label="结束"
              className="!px-1 !text-xs"
              value={end}
              onChange={(e) => change({ start, end: Number(e.target.value) })}
            >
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
            {selected.length} 台 × {duration} 小时
          </span>
          {inWindow && <span>每台 {credits(units)} Credit</span>}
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
        {submit.error && retry.current?.key === JSON.stringify(order) && <Notice>{submit.error.message}</Notice>}
        <Button variant="primary" type="submit" size="md" disabled={!ready} className="!h-10 w-full">
          {submit.isPending ? "提交中…" : selected.length ? `确认预约 · ${selected.length} 台` : "请选择节点"}
        </Button>
      </fieldset>
    </form>
  );
}
