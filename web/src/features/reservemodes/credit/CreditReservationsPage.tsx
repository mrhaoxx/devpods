import "./credit.css";
import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import {
  releaseReservation,
  getReservationCredits,
  getReservationRules,
  listReservations,
  type NodeChoice,
  type Reservation,
  type ResourceType,
} from "./api";
import { keyOf } from "../../../data/cluster";
import { useClusterFilter } from "../../../data/clusterFilter";
import { useMe, useNodeChoices } from "../../../data/queries";
import { useTopic } from "../../../data/ws/hooks";
import { Button } from "../../../design/Button";
import { ConfirmDialog } from "../../../design/ConfirmDialog";
import { EmptyState } from "../../../design/EmptyState";
import { useBulkRun } from "../../../design/BulkToast";
import { LiveMark } from "../../../design/LiveMark";
import { isPartial, dayStart, fmtTime, slotStart } from "./lib";
import { useNow } from "../../../lib/useNow";
import { BookingLedger, credits, CreditGrants, CreditSummary, useCreditQuote } from "./Credits";
import { CreditGuide } from "./CreditGuide";
import { CreditSkill } from "./CreditSkill";
import { CreditSchedule } from "./CreditSchedule";
import { CreditHistory } from "./CreditHistory";
import { CreditOrderPanel } from "./CreditOrderPanel";
import { HOUR, holdsFor, nodeKey, permits, type Hour, type Period } from "./creditSlots";
import { ReserveDialog } from "../basic/ReserveDialog";
import { ReservationDetails } from "../basic/ReservationDetails";
import { creditDetails, creditForm } from "./forms";

function RefundPreview({ row }: { row: Reservation }) {
  const q = useCreditQuote(
    row.resourceType
      ? {
          id: row.id,
          targets: [{ cluster: row.cluster, node: row.node }],
          resourceType: row.resourceType,
          start: row.start,
          end: row.end,
          release: true,
        }
      : undefined,
  );
  if (!row.resourceType) return null;
  if (q.isError) return <p className="text-warm">暂时无法预估退款，按确认时的实际金额结算。</p>;
  if (!q.data) return <p>正在核算退款…</p>;
  return q.data.refundUnits == null ? null : <p className="mt-2 text-sm font-medium text-run">预计返还 {credits(q.data.refundUnits)} Credit</p>;
}

function Planner({
  nodes,
  hours,
  now,
  rows,
  inspect,
  canManage,
}: {
  nodes: NodeChoice[];
  hours: Hour[];
  now: number;
  rows: Reservation[];
  inspect: (row: Reservation) => void;
  canManage: boolean;
}) {
  const [partial, setPartial] = useState(false);
  const [resource, setResource] = useState<ResourceType>("gpu");
  const hasGPU = nodes.some((n) => n.gpuTotal > 0);
  const type = hasGPU ? resource : "cpu";
  const [range, setRange] = useState<Period>();
  const period = range ?? { start: hours[0].time, end: hours[0].time + HOUR };
  const [selected, setSelected] = useState<string[]>([]);
  const [success, setSuccess] = useState("");
  const [pending, setPending] = useState(false);
  const holds = holdsFor(rows);
  const missing = selected.find((key) => !nodes.some((n) => keyOf(n) === key && permits(n) && (type === "cpu" || n.gpuTotal > 0)));
  const conflict = selected.find((key) => holds(key, Math.max(now, period.start), period.end, type).length);
  const problem = missing
    ? `${missing} 已不可预约，请移除该节点。`
    : conflict
      ? `${conflict} 的所选时段已有预约，请调整时间或移除该节点。`
      : undefined;
  const change = (p: Period) => {
    setSuccess("");
    setRange(p);
  };
  function changeResource(next: ResourceType) {
    if (next === type) return;
    setSuccess("");
    setResource(next);
    if (next !== "cpu") setSelected((prev) => prev.filter((k) => nodes.some((n) => keyOf(n) === k && n.gpuTotal > 0)));
  }
  function toggle(key: string) {
    change(period);
    setSelected(selected.includes(key) ? selected.filter((k) => k !== key) : [...selected, key]);
  }
  return (
    <>
      <div className="inline-flex gap-1 rounded-lg border border-line bg-sunk p-1 text-sm">
        {["完整预约", "部分预约"].map((label, i) => (
          <button
            key={label}
            type="button"
            disabled={pending}
            aria-pressed={partial === !!i}
            className="rounded-md px-4 py-1.5 text-muted aria-pressed:bg-surface aria-pressed:font-semibold aria-pressed:text-accent aria-pressed:shadow-sm"
            onClick={() => {
              setPartial(!!i);
              setSuccess("");
              setSelected([]);
            }}
          >
            {label}
          </button>
        ))}
      </div>
      {success && (
        <div role="status" className="flex justify-between gap-2 rounded-md bg-run-soft px-4 py-2 text-sm text-run">
          <span>{success}</span>
          <button aria-label="关闭成功提示" onClick={() => setSuccess("")}>
            ×
          </button>
        </div>
      )}
      <div className={partial ? "mx-auto max-w-lg" : "grid min-w-0 items-start gap-4 lg:grid-cols-[minmax(0,1fr)_320px]"}>
        {!partial && (
          <CreditSchedule
            hours={hours}
            now={now}
            nodes={nodes}
            type={type}
            period={period}
            selected={selected}
            toggle={toggle}
            change={change}
            holds={holds}
            inspect={inspect}
            disabled={pending}
            select={(keys, p, kind) => {
              change(p);
              changeResource(kind);
              setSelected((prev) => [...new Set([...prev, ...keys])]);
            }}
          />
        )}
        {!!selected.length && (
          <button
            type="button"
            className="sticky bottom-2 z-30 flex w-full items-center justify-between rounded-lg bg-accent px-4 py-3 text-sm text-white shadow-md lg:hidden"
            onClick={() => document.getElementById("credit-order")?.scrollIntoView({ block: "start", behavior: "smooth" })}
          >
            <span>
              已选 {selected.length} 台 · {(period.end - period.start) / HOUR} 小时
            </span>
            查看报价 ↓
          </button>
        )}
        <CreditOrderPanel
          partialClusters={partial ? Array.from(new Set(nodes.filter(permits).map((n) => n.cluster ?? ""))).sort() : undefined}
          type={type}
          hasGPU={hasGPU}
          setType={changeResource}
          hours={hours}
          period={period}
          change={change}
          selected={selected}
          toggle={toggle}
          clear={() => {
            setSelected([]);
            setRange(undefined);
          }}
          problem={problem}
          canManage={canManage}
          setPending={setPending}
          onBooked={(summary) => {
            setSuccess(summary);
            // Return to the calendar so the new booking is visible and the
            // form doesn't immediately quote a second, overlapping share.
            setPartial(false);
            setSelected([]);
            setRange(undefined);
          }}
        />
      </div>
    </>
  );
}

export function CreditReservationsPage({ view = "schedule" }: { view?: "schedule" | "mine" }) {
  const mine = view === "mine";
  const title = mine ? "我的预约与额度" : "节点预约（Credit）";
  const me = useMe().data;
  const qc = useQueryClient();
  const { filter, matches, setFilter } = useClusterFilter();
  const search = filter ? `?cluster=${encodeURIComponent(filter)}` : "";
  const nodesQ = useNodeChoices();
  const rules = useQuery({ queryKey: ["reservation-rules", "credit"], queryFn: getReservationRules, refetchInterval: 60_000, retry: false });
  const tick = useNow(15_000).getTime();
  const now = rules.data ? Date.parse(rules.data.now) + Math.max(0, tick - rules.dataUpdatedAt) : tick;
  const first = slotStart(now, HOUR);
  const hours = (rules.data?.creditHours ?? []).map((h) => ({ ...h, time: Date.parse(h.start) })).filter((h) => h.time >= first);
  const from = new Date(dayStart(now)).toISOString();
  const to = new Date((hours.at(-1)?.time ?? first) + HOUR).toISOString();
  const queryKey = ["reservations", "credit", from, to];
  const { fed } = useTopic({ topic: "reservations", params: { mode: "credit", from, to }, queryKey, enabled: !!rules.data });
  const timeline = useQuery({
    queryKey,
    queryFn: () => listReservations(from, to, "credit"),
    enabled: !!rules.data,
    refetchInterval: fed ? false : 30_000,
    retry: false,
  });
  const [details, inspect] = useState<Reservation>();
  const [editing, edit] = useState<Reservation>();
  const [cancel, release] = useState<Reservation[]>([]);
  const bulk = useBulkRun();
  // the clusters in credit that the caller reaches (the rules say)
  const clusters = [...(rules.data?.clusters ?? [])].sort();
  const account = useQuery({
    queryKey: ["reservations", "credits"],
    queryFn: getReservationCredits,
    enabled: clusters.length > 0,
    refetchInterval: 30_000,
    retry: false,
  });
  const visible = (row: { cluster?: string }) => clusters.includes(row.cluster ?? "") && matches(row);
  const nodes = (nodesQ.data?.items ?? []).filter((n) => n.reservable && (n.access !== "denied" || n.manageReservations) && visible(n));
  const rows = (timeline.data?.items ?? []).filter((r) => r.resourceType && visible(r));
  // A mode change or another browser's booking also affects history and the shared balance.
  const signature = JSON.stringify([clusters, timeline.data?.items.filter((b) => b.mine)]);
  const previous = useRef<string>();
  useEffect(() => {
    if (!timeline.data) return;
    if (previous.current && previous.current !== signature) {
      void qc.invalidateQueries({ queryKey: ["reservations", "mine", "credit"] });
      void qc.invalidateQueries({ queryKey: ["reservations", "credits"] });
      void qc.invalidateQueries({ queryKey: ["reservations", "quote"] });
    }
    previous.current = signature;
  }, [signature, timeline.data, qc]);

  const failure = rules.error ?? timeline.error ?? nodesQ.error;
  if (failure) return <EmptyState tone="error" title={`${title}不可用`} hint={failure.message} />;
  if (!me || !rules.data || !nodesQ.data || !timeline.data) return <EmptyState title="加载中…" />;
  const releaseLabel = cancel.length === 1 ? (cancel[0].phase === "Active" ? "提前释放" : "取消预约") : "取消所选预约";
  const changed = cancel.some((b) => {
    const latest = rows.find((r) => r.cluster === b.cluster && r.id === b.id);
    if (!visible(b) || now >= Date.parse(b.end) || (b.phase === "Upcoming" && now >= Date.parse(b.start))) return true;
    return (
      latest &&
      (latest.phase !== b.phase ||
        latest.start !== b.start ||
        latest.end !== b.end ||
        latest.quantity !== b.quantity ||
        latest.resourceType !== b.resourceType)
    );
  });
  async function confirmRelease() {
    release([]);
    await bulk.run(releaseLabel, cancel, releaseReservation, nodeKey);
    void qc.invalidateQueries({ queryKey: ["reservations"] });
    void qc.invalidateQueries({ queryKey: ["node-choices"] });
  }
  return (
    <div className="mx-auto max-w-[1700px] space-y-4 p-3 sm:p-5">
      <header className="flex flex-wrap items-center justify-between gap-2">
        <h1 className="text-lg font-semibold tracking-tight">{title}</h1>
        <div className="ml-auto flex flex-wrap items-center justify-end gap-x-3 gap-y-1">
          <LiveMark fed={fed} />
          {mine ? (
            <Link
              to={"/reservations/credit" + search}
              className="inline-flex h-9 items-center rounded-md bg-accent px-3 text-sm font-semibold text-surface hover:bg-accent-hi"
            >
              去预约
            </Link>
          ) : (
            <>
              <CreditGuide rules={rules.data} />
              <CreditSkill me={me} />
            </>
          )}
        </div>
      </header>
      {clusters.length > 0 && (
        <CreditSummary clusters={clusters.filter(Boolean)} account={account}>
          {!mine && (
            <Link
              to={"/reservations/credit/mine" + search}
              className="inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 font-medium text-accent hover:bg-accent-soft"
            >
              我的预约与额度 <span aria-hidden="true">→</span>
            </Link>
          )}
        </CreditSummary>
      )}
      {mine ? (
        <>
          <CreditHistory
            key={"history-" + filter}
            user={me.user}
            clusters={clusters}
            cluster={filter}
            inspect={inspect}
            edit={edit}
            release={release}
          />
          {clusters.length > 0 && account.data && <CreditGrants account={account.data} />}
        </>
      ) : !nodes.length ? (
        <EmptyState
          title="当前范围没有可预约的配额制节点"
          hint={filter ? <Button onClick={() => setFilter("")}>查看全部集群</Button> : "管理员可以在集群设置中启用配额制预约。"}
        />
      ) : hours.length ? (
        <Planner
          key={"planner-" + filter}
          nodes={nodes}
          hours={hours}
          now={now}
          rows={rows}
          inspect={inspect}
          canManage={me.admin || !!me.permissions?.manageReservations}
        />
      ) : (
        <EmptyState title="暂无可用的配额时段" hint="请刷新预约规则。" />
      )}
      {details && visible(details) && (
        <ReservationDetails
          b={details}
          variant={creditDetails}
          canManage={details.canManage ?? (details.mine || me.admin)}
          onClose={() => inspect(undefined)}
          onEdit={
            isPartial(details.resourceType) && details.phase === "Active"
              ? undefined
              : () => {
                  edit(details);
                  inspect(undefined);
                }
          }
          onCancel={() => {
            release([details]);
            inspect(undefined);
          }}
        >
          <BookingLedger booking={details} account={account.data} />
        </ReservationDetails>
      )}
      {editing && visible(editing) && (
        <ReserveDialog
          key={editing.id}
          draft={{ node: nodeKey(editing), start: Date.parse(editing.start), end: Date.parse(editing.end), edit: editing }}
          nodes={nodes}
          blocks={rows}
          rules={rules.data}
          now={now}
          forOthers={false}
          partialIn={() => false}
          variant={creditForm(rules.data)}
          onClose={() => edit(undefined)}
        />
      )}
      <ConfirmDialog
        open={!!cancel.length && cancel.every(visible)}
        onOpenChange={(open) => !open && release([])}
        title={`${releaseLabel}？`}
        danger
        disabled={changed}
        confirmLabel={releaseLabel}
        onConfirm={confirmRelease}
      >
        {changed ? (
          <p className="text-fail">预约时段、资源或状态已变化，请关闭弹窗后重新确认。</p>
        ) : cancel.length === 1 ? (
          <>
            {nodeKey(cancel[0])} · {fmtTime(cancel[0].start).slice(0, 11)} – {fmtTime(cancel[0].end).slice(0, 11)}
            <RefundPreview row={cancel[0]} />
          </>
        ) : (
          <p>共 {cancel.length} 份预约，将按每台机器的实际扣款分别结算。</p>
        )}
        <p className="mt-2">每小时按确认时的剩余时间结算，已开始的小时和已过期的额度不退。</p>
        {cancel.some((b) => b.phase === "Active") && <p className="mt-2">仅靠这些预约运行的 DevPod 将自动休眠。</p>}
      </ConfirmDialog>
      {bulk.toast}
    </div>
  );
}
