import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { listMyReservations, type Reservation } from "../../data/api";
import { Badge } from "../../design/Badge";
import { Button } from "../../design/Button";
import { EmptyState } from "../../design/EmptyState";
import { Notice } from "../../design/Form";
import { fmtAmount, fmtTime } from "../../lib/reservations";
import { credits } from "./Credits";
import { live, nodeKey } from "./creditSlots";
import { phaseLabel } from "./ReservationDetails";

export function CreditHistory({
  cluster,
  visible,
  inspect,
  edit,
  release,
}: {
  cluster: string;
  visible: (row: Reservation) => boolean;
  inspect: (row: Reservation) => void;
  edit: (row: Reservation) => void;
  release: (rows: Reservation[]) => void;
}) {
  const [checked, setChecked] = useState<string[]>([]);
  const [cursors, setCursors] = useState<string[]>([""]);
  const cursor = cursors.at(-1);
  const history = useQuery({
    queryKey: ["reservations", "mine", "credit", cluster, cursor],
    queryFn: () => listMyReservations(cursor, 10, "credit", cluster),
    refetchInterval: 30_000,
    retry: false,
  });
  const rows = history.data?.items.filter((r) => r.mine && r.resourceType && visible(r)) ?? [];
  const next = history.data?.next;
  function changePage(stack: string[]) {
    setChecked([]);
    setCursors(stack);
  }
  const selected = rows.filter((r) => live(r) && checked.includes(r.id));
  return (
    <section className="overflow-hidden rounded-xl border border-line bg-surface" aria-label="我的预约">
      <div className="flex min-h-12 items-center justify-between px-4">
        <h2 className="text-sm font-semibold">我的预约</h2>
        {!!selected.length && (
          <Button variant="danger" onClick={() => release(selected)}>
            取消所选（{selected.length}）
          </Button>
        )}
      </div>
      {history.error && (
        <Notice>
          {history.error.message}{" "}
          {cursor && <button className="underline" onClick={() => changePage([""])}>返回第一页</button>}
        </Notice>
      )}
      {!rows.length ? (
        <EmptyState title={history.isLoading ? "加载中…" : "暂无配额预约"} />
      ) : (
        <div className="relative max-h-[45dvh] overflow-auto">
          <table aria-label="我的预约" className="w-full text-left text-xs whitespace-nowrap max-md:block">
            <thead className="sticky top-0 z-10 border-y border-line bg-paper text-muted max-md:sr-only">
              <tr>
                {["节点", "资源", "预约时间（北京时间）", "预约方式", "实付 / Credit", "状态", "操作"].map((label) => (
                  <th key={label} className="px-4 py-2 font-medium">
                    {label}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody className="max-md:block">
              {rows.map((b) => (
                <tr
                  key={b.id}
                  className="border-b border-line last:border-none hover:bg-paper max-md:flex max-md:flex-wrap max-md:items-center max-md:gap-x-3 max-md:gap-y-1.5 max-md:px-4 max-md:py-3 md:[&_td]:px-4 md:[&_td]:py-2"
                >
                  <td className="max-md:flex max-md:min-w-0 max-md:flex-1 max-md:items-center">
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
                  <td>{fmtAmount(b)}</td>
                  <td className="max-md:order-1 max-md:basis-full">
                    <span className="text-muted md:hidden">北京时间 · </span>
                    {fmtTime(b.start).slice(0, 11)} –{" "}
                    {b.phase === "Cancelled" && Date.parse(b.end) <= Date.parse(b.start) ? "已取消" : fmtTime(b.end).slice(0, 11)}
                  </td>
                  <td className="max-md:order-2 max-md:text-muted">
                    {b.channel === "priority" ? "优先预约" : b.channel === "open" ? "开放预约" : "普通预约"}
                  </td>
                  <td className="mono max-md:order-2">
                    {b.paidUnits != null ? (
                      <>
                        {credits(b.paidUnits)}
                        <span className="md:hidden"> Credit</span>
                      </>
                    ) : (
                      "—"
                    )}
                  </td>
                  <td>
                    <Badge tone={b.phase === "Active" ? "run" : b.phase === "Upcoming" ? "accent" : "idle"}>{phaseLabel[b.phase]}</Badge>
                  </td>
                  <td className="space-x-3 max-md:order-3 max-md:ml-auto">
                    {live(b) ? (
                      <>
                        <button className="text-accent hover:underline" onClick={() => edit(b)}>
                          修改
                        </button>
                        <button className="text-fail hover:underline" onClick={() => release([b])}>
                          {b.phase === "Active" ? "提前释放" : "取消预约"}
                        </button>
                      </>
                    ) : (
                      <button className="text-accent hover:underline" onClick={() => inspect(b)}>
                        详情
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {(cursors.length > 1 || next) && (
        <nav aria-label="预约翻页" className="flex items-center justify-center gap-3 border-t border-line p-2">
          <Button disabled={cursors.length === 1} onClick={() => changePage(cursors.slice(0, -1))}>
            上一页
          </Button>
          <span className="text-xs text-muted" aria-live="polite">第 {cursors.length} 页</span>
          <Button disabled={!next} onClick={() => next && changePage([...cursors, next])}>
            下一页
          </Button>
        </nav>
      )}
    </section>
  );
}
