import { useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiFailure, listMyReservations, type Reservation } from "./api";
import { Badge } from "../../../design/Badge";
import { Button } from "../../../design/Button";
import { EmptyState } from "../../../design/EmptyState";
import { Notice } from "../../../design/Form";
import { fmtAmount, fmtTime, isPartial } from "./lib";
import { creditPageSize, credits, Pager } from "./Credits";
import { live, nodeKey } from "./creditSlots";
import { phaseLabel } from "../basic/ReservationDetails";

const historyBatchSize = 10; // Fetch the API maximum before grouping nodes into orders.
type HistoryPage = Awaited<ReturnType<typeof listMyReservations>>;

// A single order can span several node pages, even after one node is archived.
// Refresh live pages, then reuse the settled suffix at the same signed cursor.
async function loadHistory(cluster: string, signal: AbortSignal, previous: HistoryPage[] = []) {
  const settled = new Map<string, number>();
  for (let i = previous.length - 1; i > 0 && !previous[i].items.some(live); i--) {
    const cursor = previous[i - 1].next;
    if (cursor) settled.set(cursor, i);
  }
  const pages: HistoryPage[] = [];
  const seen = new Set<string>();
  let cursor: string | undefined;
  do {
    signal.throwIfAborted();
    const page = await listMyReservations(cursor, historyBatchSize, "credit", cluster);
    pages.push(page);
    cursor = page.next;
    if (cursor) {
      if (seen.has(cursor)) throw new Error("预约历史分页异常，请重试");
      seen.add(cursor);
      const match = settled.get(cursor);
      if (match != null) return pages.concat(previous.slice(match));
    }
  } while (cursor);
  return pages;
}

function groupOrders(pages: HistoryPage[], cluster: string, clusters: string[]) {
  const orders = new Map<string, Reservation[]>();
  for (const page of pages) {
    for (const row of page.items) {
      const name = row.cluster ?? "";
      if (!row.mine || !row.resourceType || !clusters.includes(name) || (cluster && cluster !== name)) continue;
      const key = row.bookingId || "node:" + row.id;
      const order = orders.get(key);
      if (order) order.push(row);
      else orders.set(key, [row]);
    }
  }
  return [...orders.entries()];
}

function period(b: Reservation) {
  const end = b.phase === "Cancelled" && Date.parse(b.end) <= Date.parse(b.start) ? "已取消" : fmtTime(b.end).slice(0, 11);
  return fmtTime(b.start).slice(0, 11) + " – " + end;
}

// A node may have been edited or released independently of its siblings.
function OrderFields({ rows }: { rows: Reservation[] }) {
  const first = rows[0];
  const paid = rows.every((b) => b.paidUnits != null) ? rows.reduce((sum, b) => sum + b.paidUnits!, 0) : undefined;
  const phases = [...new Set(rows.map((b) => b.phase))];
  return (
    <>
      <td>{rows.every((b) => b.resourceType === first.resourceType) ? fmtAmount(first) : "多种资源"}</td>
      <td className="max-md:order-1 max-md:basis-full">
        <span className="text-muted md:hidden">北京时间 · </span>
        {rows.every((b) => b.start === first.start && b.end === first.end) ? period(first) : "多个时段"}
      </td>
      <td className="max-md:order-2 max-md:text-muted">
        {first.channel === "priority" ? "优先预约" : first.channel === "open" ? "开放预约" : "普通预约"}
      </td>
      <td className="mono max-md:order-2">
        {paid == null ? "—" : <>{credits(paid)}<span className="md:hidden"> Credit</span></>}
      </td>
      <td className="space-x-1">
        {phases.map((phase) => (
          <Badge key={phase} tone={phase === "Active" ? "run" : phase === "Upcoming" ? "accent" : "idle"}>
            {phaseLabel[phase]}{phases.length > 1 && " " + rows.filter((b) => b.phase === phase).length}
          </Badge>
        ))}
      </td>
    </>
  );
}

const rowStyle = "border-b border-line hover:bg-paper max-md:flex max-md:flex-wrap max-md:items-center max-md:gap-x-3 max-md:gap-y-1.5 max-md:px-4 max-md:py-3 md:[&_td]:px-4 md:[&_td]:py-2";

export function CreditHistory({
  user,
  cluster,
  clusters,
  inspect,
  edit,
  release,
}: {
  user: string;
  cluster: string;
  clusters: string[];
  inspect: (row: Reservation) => void;
  edit: (row: Reservation) => void;
  release: (rows: Reservation[]) => void;
}) {
  const client = useQueryClient();
  const [checked, setChecked] = useState<string[]>([]);
  const [expanded, setExpanded] = useState<string[]>([]);
  const [requestedPage, setPage] = useState(1);
  const queryKey = ["reservations", "mine", "credit", user, cluster, clusters];
  const history = useQuery({
    queryKey,
    queryFn: ({ signal }) => loadHistory(cluster, signal, client.getQueryData<HistoryPage[]>(queryKey)),
    refetchInterval: 30_000,
    retry: (count, err) => count === 0 && err instanceof ApiFailure && err.status === 409,
  });
  const orders = useMemo(() => groupOrders(history.data ?? [], cluster, clusters), [history.data, cluster, clusters]);
  const page = Math.min(requestedPage, Math.max(1, Math.ceil(orders.length / creditPageSize)));
  const start = (page - 1) * creditPageSize;
  const current = orders.slice(start, start + creditPageSize);
  function changePage(next: number) {
    setChecked([]);
    setExpanded([]);
    setPage(next);
  }
  function toggle(key: string, rows: Reservation[]) {
    if (expanded.includes(key)) {
      setExpanded(expanded.filter((k) => k !== key));
      setChecked(checked.filter((id) => !rows.some((b) => b.id === id)));
    } else {
      setExpanded([...expanded, key]);
    }
  }
  const selected = current.flatMap(([key, rows]) =>
    rows.length === 1 || expanded.includes(key) ? rows.filter((b) => live(b) && checked.includes(b.id)) : [],
  );
  return (
    <section className="overflow-hidden rounded-xl border border-line bg-surface" aria-label="我的预约">
      <div className="flex min-h-12 items-center justify-between px-4">
        <h2 className="text-sm font-semibold">我的预约</h2>
        {!!selected.length && (
          <Button variant="danger" onClick={() => release(selected)}>
            取消或提前释放所选（{selected.length}）
          </Button>
        )}
      </div>
      {history.error && (
        <Notice>
          {history.error.message}{" "}
          <button className="underline" onClick={() => void history.refetch()}>重试</button>
        </Notice>
      )}
      {!current.length ? (
        !history.error && <EmptyState title={history.isLoading ? "加载中…" : "暂无配额预约"} />
      ) : (
        <div className="relative overflow-x-auto">
          <table aria-label="我的预约" className="w-full text-left text-xs whitespace-nowrap max-md:block">
            <thead className="border-y border-line bg-paper text-muted max-md:sr-only">
              <tr>
                {["节点", "资源", "预约时间（北京时间）", "预约方式", "实付 / Credit", "状态", "操作"].map((label) => (
                  <th key={label} className="px-4 py-2 font-medium">
                    {label}
                  </th>
                ))}
              </tr>
            </thead>
            {current.map(([key, rows]) => {
              const multi = rows.length > 1;
              const open = expanded.includes(key);
              return (
                <tbody key={key} className="max-md:block last:[&_tr:last-child]:border-none">
                  {multi && (
                    <tr className={rowStyle}>
                      <td className="max-md:flex-1">
                        <button className="inline-flex items-center gap-2 font-semibold text-accent hover:underline" aria-expanded={open} onClick={() => toggle(key, rows)}>
                          <svg className={open ? "rotate-90" : ""} aria-hidden="true" width="13" height="13" viewBox="0 0 16 16" fill="none">
                            <path d="m6 3 5 5-5 5" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
                          </svg>
                          {rows.length} 个节点
                        </button>
                      </td>
                      <OrderFields rows={rows} />
                      <td className="max-md:order-3 max-md:ml-auto">
                        <button className="text-accent hover:underline" aria-expanded={open} onClick={() => toggle(key, rows)}>
                          {open ? "收起" : "展开"}
                        </button>
                      </td>
                    </tr>
                  )}
                  {(!multi || open) && rows.map((b) => (
                    <tr key={b.id} className={rowStyle + (multi ? " bg-paper/60" : "")}>
                      <td className="max-md:flex max-md:min-w-0 max-md:flex-1 max-md:items-center">
                        {multi && <span aria-hidden="true" className="mr-2 inline-block h-3 w-3 border-b border-l border-line-strong align-top" />}
                        {live(b) && (
                          <input
                            type="checkbox"
                            className="mr-2 align-middle accent-accent"
                            checked={checked.includes(b.id)}
                            aria-label={`选择 ${nodeKey(b)} ${fmtTime(b.start)}`}
                            onChange={() => setChecked(checked.includes(b.id) ? checked.filter((k) => k !== b.id) : [...checked, b.id])}
                          />
                        )}
                        <button className="mono truncate font-medium text-accent hover:underline" onClick={() => inspect(b)}>
                          {nodeKey(b)}
                        </button>
                      </td>
                      <OrderFields rows={[b]} />
                      <td className="space-x-3 max-md:order-3 max-md:ml-auto">
                        {live(b) ? (
                          <>
                            {(!isPartial(b.resourceType) || b.phase === "Upcoming") && <button className="text-accent hover:underline" onClick={() => edit(b)}>修改</button>}
                            <button className="text-fail hover:underline" onClick={() => release([b])}>
                              {b.phase === "Active" ? "提前释放" : "取消预约"}
                            </button>
                          </>
                        ) : (
                          <button className="text-accent hover:underline" onClick={() => inspect(b)}>详情</button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              );
            })}
          </table>
        </div>
      )}
      <Pager
        label="预约翻页"
        page={page}
        hasNext={start + creditPageSize < orders.length}
        previous={() => changePage(page - 1)}
        next={() => changePage(page + 1)}
      />
    </section>
  );
}
