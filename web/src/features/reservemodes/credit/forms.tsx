// What a credit booking adds to the console's reservation form and details
// (reservemodes/basic): whole hours, its resource type, a purpose it must
// have, the quote an edit takes; its holder's name, its channel, what was
// paid, its order.
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import type { DetailsVariant } from "../basic/ReservationDetails";
import type { ReserveVariant, VariantForm, VariantPart } from "../basic/ReserveDialog";
import { patchReservation, type CreditOrder, type Reservation, type ReservationRules, type BookingType } from "./api";
import { CreditPurpose, CreditResource, credits, QuoteSummary, useCreditQuote, validCreditPurpose } from "./Credits";
import { PartialFields, limitHint } from "./PartialFields";
import { isPartial, fmtAmount, reservationAccount, reservationName } from "./lib";

/** creditForm: the form for a credit booking's edit. */
export const creditForm = (rules: ReservationRules): ReserveVariant => ({
  granularitySeconds: rules.creditGranularitySeconds ?? 3600,
  limits: false, // the quote decides how long and how far ahead
  wide: true,
  use: useCreditPart,
});

function useCreditPart({ edit, period, problem, purpose, setPurpose, first, touch }: VariantForm): VariantPart {
  const qc = useQueryClient();
  const b = edit as Reservation | undefined;
  const [resourceType, setResource] = useState<BookingType>(b?.resourceType ?? "whole");
  const [quantity, setQuantity] = useState(b?.quantity ?? 4);
  const changed =
    !!b &&
    (Date.parse(b.start) !== Date.parse(period.start) ||
      Date.parse(b.end) !== Date.parse(period.end) ||
      b.resourceType !== resourceType ||
      (isPartial(resourceType) && quantity !== b.quantity));
  const order: CreditOrder | undefined =
    b?.resourceType && !problem && changed
      ? {
          targets: [{ cluster: b.cluster, node: b.node }],
          id: b.id,
          start: period.start,
          end: period.end,
          resourceType,
          ...(isPartial(resourceType) ? { quantity } : {}),
          purpose: purpose.trim(),
        }
      : undefined;
  const quote = useCreditQuote(order);
  return {
    amount: isPartial(resourceType) ? (
      <PartialFields
        kind={resourceType}
        quantity={quantity}
        onChange={(kind, n) => {
          setResource(kind);
          setQuantity(n);
          touch();
        }}
      />
    ) : (
      <CreditResource
        value={resourceType}
        onChange={(v) => {
          setResource(v);
          touch();
        }}
        cpuOnly={first?.gpuTotal === 0}
      />
    ),
    purpose: (
      <CreditPurpose
        value={purpose}
        onChange={(value) => {
          setPurpose(value);
          touch();
        }}
      />
    ),
    summary: order && <QuoteSummary quote={quote.data} error={quote.error} edit forUser={b?.user} />,
    ready: validCreditPurpose(purpose) && (!order || (!!quote.data && !quote.isError && !quote.isFetching)),
    saveEdit: async (edit, times) => {
      const body: Parameters<typeof patchReservation>[1] = { ...times };
      if (order || purpose.trim() !== (edit.purpose ?? "")) body.purpose = purpose.trim();
      if (order && quote.data) {
        body.resourceType = order.resourceType;
        body.quantity = order.quantity;
        body.quoteId = quote.data.quoteId;
      }
      if (Object.keys(body).length > 0) await patchReservation(edit, body);
    },
    // a booking the console refused may have changed meanwhile
    onError: () => void qc.invalidateQueries({ queryKey: ["reservations"] }),
  };
}

/** creditDetails: what a credit booking's details say besides the console's. */
export const creditDetails: DetailsVariant<Reservation> = {
  name: reservationName,
  account: reservationAccount,
  amount: fmtAmount,
  rows: (b, row) => (
    <>
      {isPartial(b.resourceType) &&
        row(
          "可申请",
          <>
            {b.cpu} 核 CPU · {b.memoryMiB != null && `${b.memoryMiB} MiB 内存 · `}{b.gpu} 张 GPU
            <p className="mt-1 text-muted">{limitHint}</p>
          </>,
        )}
      {b.channel && row("预约方式", b.channel === "priority" ? "优先预约" : "开放预约")}
      {b.paidUnits != null && row("本机实付", `${credits(b.paidUnits)} Credit`)}
      {b.bookingId && row("订单号", <span className="mono break-all">{b.bookingId}</span>)}
    </>
  ),
};
