import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  listAdminCredits, listCreditAudit, type AdminCredit, type CreditAuditView,
  type CreditEntryGroup, type Reservation,
} from "../../data/api";
import { useClusterFilter } from "../../data/clusterFilter";
import { Badge } from "../../design/Badge";
import { Button } from "../../design/Button";
import { Drawer } from "../../design/Drawer";
import { EmptyState } from "../../design/EmptyState";
import { Input, Notice } from "../../design/Form";
import { fmtAmount, fmtTime, fromInput, toInput } from "../../lib/reservations";
import { credits } from "./Credits";
import { nodeKey } from "./creditSlots";
import { phaseLabel } from "./ReservationDetails";

const when = (iso: string) => toInput(Date.parse(iso)).replace("T", " ");
const tabs = { grants: "额度明细", bookings: "历史预约", entries: "消费流水" };

function Pager({ page, hasNext, previous, next }: { page: number; hasNext: boolean; previous: () => void; next: () => void }) {
  if (page === 1 && !hasNext) return null;
  return (
    <nav aria-label="翻页" className="flex items-center justify-center gap-3 border-t border-line p-3">
      <Button disabled={page === 1} onClick={previous}>上一页</Button>
      <span className="text-xs text-muted" aria-live="polite">第 {page} 页</span>
      <Button disabled={!hasNext} onClick={next}>下一页</Button>
    </nav>
  );
}

export function AdminCreditsPage() {
  const [input, setInput] = useState("");
  const [search, setSearch] = useState("");
  const [page, setPage] = useState(1);
  const [selected, select] = useState("");
  const { filter } = useClusterFilter();
  const q = useQuery({
    queryKey: ["admin", "credits", search, page],
    queryFn: () => listAdminCredits(search, page),
    retry: false,
  });
  const data = q.data;
  const account = data?.items.find((row) => row.user === selected);
  function find(value: string) {
    setSearch(value.trim());
    setPage(1);
  }
  return (
    <div className="mx-auto max-w-6xl space-y-4 p-3 sm:p-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold">Credit 管理</h1>
          <p className="mt-1 text-xs text-muted">
            余额和累计消耗由所有 Credit 集群共享。累计消耗已扣除实际退款。
          </p>
        </div>
        <Button disabled={q.isFetching} onClick={() => void q.refetch()}>刷新</Button>
      </div>
      <section className="overflow-hidden rounded-xl border border-line bg-surface" aria-label="用户额度">
        <div className="flex flex-wrap items-center justify-between gap-3 p-4">
          <h2 className="text-sm font-semibold">用户额度 {data && <span className="ml-1 font-normal text-muted">共 {data.total} 人</span>}</h2>
          <form className="flex items-center gap-2" onSubmit={(e) => { e.preventDefault(); find(input); }}>
            <Input type="search" aria-label="用户名或姓名" placeholder="搜索用户名或姓名" className="min-w-0 sm:w-56"
              value={input} onChange={(e) => { setInput(e.target.value); if (!e.target.value) find(""); }} />
            <Button type="submit" size="md">搜索</Button>
          </form>
        </div>
        {q.error && <Notice>{q.error.message}</Notice>}
        {q.isLoading && <EmptyState title="正在加载额度…" />}
        {data && (data.total === 0 ? <EmptyState title={search ? "没有匹配的用户" : "暂无用户"} /> : (
          <>
            <table aria-label="用户额度" className="w-full text-left text-sm max-sm:block">
              <thead className="border-y border-line bg-paper text-xs text-muted max-sm:sr-only [&_th]:px-4 [&_th]:py-3 [&_th]:font-medium">
                <tr>
                  <th>用户名</th><th>姓名</th>
                  <th className="text-right">当前余额（Credit）</th><th className="text-right">累计消耗（Credit）</th>
                  <th className="text-right">操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line max-sm:block">
                {data.items.map((a) => (
                  <tr key={a.user} className="hover:bg-paper max-sm:grid max-sm:grid-cols-2 max-sm:gap-2 max-sm:border-t max-sm:border-line max-sm:p-4 sm:[&_td]:px-4 sm:[&_td]:py-3">
                    <td className="mono break-all">{a.user}</td>
                    <td className="break-all max-sm:text-right">{a.displayName?.trim() || "—"}</td>
                    <td className="mono font-semibold text-accent sm:text-right">
                      <span className="block text-xs font-normal text-muted sm:hidden">当前余额（Credit）</span>{credits(a.balanceUnits)}
                    </td>
                    <td className="mono text-right">
                      <span className="block text-xs text-muted sm:hidden">累计消耗（Credit）</span>{credits(a.totalUsedUnits)}
                    </td>
                    <td className="text-right max-sm:col-span-2">
                      <Button className="text-accent" onClick={() => select(a.user)} aria-label={`查看详情 ${a.user}`}>查看详情</Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            <Pager page={data.page} hasNext={data.page * data.pageSize < data.total}
              previous={() => setPage(data.page - 1)} next={() => setPage(data.page + 1)} />
          </>
        ))}
      </section>
      {account && data && (
        <Drawer open onOpenChange={(open) => { if (!open) select(""); }} width={740}
          title={account.displayName ? `${account.displayName}（${account.user}）` : account.user}>
          <AccountDetails key={account.user} account={account} weekly={data.weeklyUnits} cluster={filter} />
        </Drawer>
      )}
    </div>
  );
}

function AccountDetails({ account, weekly, cluster }: { account: AdminCredit; weekly: number; cluster: string }) {
  const [tab, setTab] = useState<keyof typeof tabs>("grants");
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-2 gap-3 rounded-xl border border-line bg-gradient-to-r from-accent-soft/60 to-surface p-4 text-xs">
        <div>
          <p className="mb-1 text-muted">当前余额</p>
          <span className="mono text-xl font-semibold text-accent">{credits(account.balanceUnits)}</span> Credit
        </div>
        <div>
          <p className="mb-1 text-muted">累计消耗</p>
          <span className="mono text-xl font-semibold">{credits(account.totalUsedUnits)}</span> Credit
        </div>
      </div>
      <div className="flex gap-4 border-b border-line text-sm">
        {(Object.keys(tabs) as (keyof typeof tabs)[]).map((key) => (
          <button key={key} aria-pressed={tab === key} onClick={() => setTab(key)}
            className="border-b-2 border-transparent px-1 pb-2 text-muted aria-pressed:border-accent aria-pressed:font-semibold aria-pressed:text-accent">
            {tabs[key]}
          </button>
        ))}
      </div>
      {tab === "grants" ? (
        <div className="space-y-3 text-xs">
          <p className="text-muted">当前每周发放 {credits(weekly)} Credit。以下为有效批次，时间均为北京时间。</p>
          {!account.grants?.length ? <EmptyState title="暂无有效额度" /> : (
            <div className="relative overflow-auto rounded-lg border border-line">
              <table className="w-full text-left whitespace-nowrap [&_td]:p-3 [&_th]:p-3 [&_th]:font-medium">
                <thead className="bg-paper text-muted">
                  <tr><th>发放时间</th><th>到期时间</th><th className="text-right">发放 Credit</th><th className="text-right">剩余 Credit</th></tr>
                </thead>
                <tbody className="divide-y divide-line">
                  {account.grants.map((g) => (
                    <tr key={g.issuedAt}>
                      <td>{when(g.issuedAt)}</td><td>{when(g.expiresAt)}</td>
                      <td className="mono text-right">{g.issuedUnits == null ? "未记录" : credits(g.issuedUnits)}</td>
                      <td className="mono text-right font-semibold">{credits(g.remainingUnits)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      ) : <AuditHistory key={tab + cluster} user={account.user} view={tab} cluster={cluster} />}
    </div>
  );
}

function AuditHistory({ user, view, cluster }: { user: string; view: CreditAuditView; cluster: string }) {
  const [start, setStart] = useState("");
  const [end, setEnd] = useState("");
  const [cursors, setCursors] = useState([""]);
  const cursor = cursors[cursors.length - 1];
  const valid = !start || !end || start <= end;
  const entries = view === "entries";
  const history = useQuery({
    queryKey: ["admin", "credit-history", user, view, cluster, start, end, cursor],
    queryFn: () => listCreditAudit(user, view, {
      cluster, cursor,
      from: start && new Date(fromInput(start + "T00:00")).toISOString(),
      // Include the entire last selected day in Asia/Shanghai.
      to: end && new Date(fromInput(end + "T00:00") + 86400_000).toISOString(),
    }),
    enabled: valid,
    retry: false,
  });
  const next = history.data?.next;
  const rows = history.data?.items ?? [];
  return (
    <div className="space-y-3 text-xs">
      <p className="text-muted">{cluster || "全部集群"} · 按{entries ? "扣费或退款时间" : "预约时段"}筛选（北京时间）</p>
      <div className="flex flex-wrap items-center gap-2">
        <Input aria-label="起始日期" type="date" className="max-w-40" value={start}
          onChange={(e) => { setStart(e.target.value); setCursors([""]); }} />
        至
        <Input aria-label="截止日期" type="date" className="max-w-40" value={end}
          onChange={(e) => { setEnd(e.target.value); setCursors([""]); }} />
        <Button disabled={!start && !end} onClick={() => { setStart(""); setEnd(""); setCursors([""]); }}>清空日期</Button>
      </div>
      {!valid && <Notice>截止日期不能早于起始日期</Notice>}
      {history.error && (
        <Notice>
          {history.error.message}{" "}
          {cursor ? <button className="underline" onClick={() => setCursors([""])}>返回第一页</button>
            : <button className="underline" onClick={() => void history.refetch()}>重试</button>}
        </Notice>
      )}
      {history.isLoading && <EmptyState title="正在加载…" />}
      {history.data && !rows.length && <EmptyState title={next ? "本页没有匹配记录，请继续翻页" : `暂无匹配的${tabs[view]}`} />}
      {rows.length > 0 && (
        <ul className="divide-y divide-line overflow-hidden rounded-lg border border-line">
          {rows.map((row, i) => "entries" in row
            ? <Transactions key={i} group={row} />
            : <Booking key={row.id} row={row} />)}
        </ul>
      )}
      <Pager page={cursors.length} hasNext={!!next} previous={() => setCursors(cursors.slice(0, -1))}
        next={() => next && setCursors([...cursors, next])} />
    </div>
  );
}

function Booking({ row }: { row: Reservation }) {
  return (
    <li className="space-y-2 p-3">
      <div className="flex flex-wrap items-center gap-2">
        <span className="mono break-all text-sm font-medium">{nodeKey(row)}</span>
        <Badge tone={row.phase === "Active" ? "run" : row.phase === "Upcoming" ? "accent" : "neutral"}>{phaseLabel[row.phase]}</Badge>
        <span>{fmtAmount(row)} · {row.channel === "open" ? "开放预约" : "优先预约"}</span>
        {row.paidUnits != null && <span className="ml-auto font-medium">实付 {credits(row.paidUnits)} Credit</span>}
      </div>
      <p>{when(row.start)} – {when(row.end)}</p>
      <p className="break-words text-muted">用途 · {row.purpose || "未填写"}</p>
      {row.cancelledBy && <p className="break-all text-muted">取消人 · {row.cancelledBy}</p>}
      <p className="mono break-all text-faint">{row.bookingId}</p>
    </li>
  );
}

function Transactions({ group }: { group: CreditEntryGroup }) {
  return (
    <li className="space-y-2 p-3">
      {group.entries.map((entry, index) => (
        <div key={index} className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <span className="text-muted">{when(entry.at)}:{fmtTime(entry.at).slice(-2)}</span>
          <span className="mono break-all">{entry.cluster && entry.cluster + "/"}{entry.node}</span>
          <span className="ml-auto">{entry.reason === "refund" ? "退款" : "扣费"}</span>
          <span className={`mono font-medium ${entry.deltaUnits > 0 ? "text-run" : ""}`}>
            {entry.deltaUnits > 0 ? "+" : ""}{credits(entry.deltaUnits)} Credit
          </span>
          <span className="mono basis-full break-all text-faint">{entry.bookingId}</span>
        </div>
      ))}
    </li>
  );
}
