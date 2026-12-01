// 预约's strip (design 2026-12-01), the viewer's own: the reservation they
// are in now, counting down, with what its end does; their next one,
// counting down to its start; what that start will clear. It is its
// topic's (reservations.mine), pushed as it changes; the socket away, it
// is asked for every 30 s. A cell with nothing to say says so quietly;
// where it cannot be read at all, the strip is not drawn.
import { useQuery } from "@tanstack/react-query";
import { reservationsNext, type NextReservation } from "../../data/api";
import { useTopic } from "../../data/ws/hooks";
import { Countdown } from "../../design/Clock";
import { fmtClock } from "../../lib/reservations";

function Cell({ name, children }: { name: string; children: React.ReactNode }) {
  return (
    <div role="group" aria-label={name} className="min-w-0 border-r border-line px-3.5 py-2.5 last:border-r-0">
      <div className="text-[11px] text-muted">{name}</div>
      {children}
    </div>
  );
}
const Quiet = ({ children }: { children: React.ReactNode }) => <div className="mt-1 text-xs text-faint">{children}</div>;
const Note = ({ children }: { children: React.ReactNode }) => <div className="mt-0.5 truncate text-xs text-muted">{children}</div>;
const share = (r: NextReservation) => `${r.node} · ${r.gpu !== undefined ? `${r.gpu} 卡` : r.cpu !== undefined ? `${r.cpu} 核` : "整机"}`;

export const NEXT_KEY = ["reservations", "next"] as const;

export function MineStrip() {
  const { fed } = useTopic({ topic: "reservations.mine", params: {}, queryKey: NEXT_KEY });
  const q = useQuery({ queryKey: NEXT_KEY, queryFn: reservationsNext, refetchInterval: fed ? false : 30_000, retry: false });
  if (!q.data) return null;
  const { current, next } = q.data;
  const clears = next?.clears ?? [];
  const whose = [...new Set(clears.map((c) => c.devpod || c.owner).filter(Boolean))];
  return (
    <div role="group" aria-label="我的预约" className="grid grid-cols-1 rounded-md border border-line bg-surface sm:grid-cols-3">
      <Cell name="正在用的预约">
        {current ? (
          <>
            <div className="text-lg leading-tight font-semibold">
              <Countdown until={current.end} done="已结束" />
              <span className="ml-1.5 text-[11px] font-normal text-muted">后结束</span>
            </div>
            <Note>
              {share(current)}
              {current.atEnd?.length ? `，结束后 ${current.atEnd.join("、")} 会休眠` : ""}
            </Note>
          </>
        ) : (
          <Quiet>现在没有预约</Quiet>
        )}
      </Cell>
      <Cell name="下一个预约">
        {next ? (
          <>
            <div className="text-lg leading-tight font-semibold">
              <Countdown until={next.start} done="现在" />
              <span className="ml-1.5 text-[11px] font-normal text-muted">后开始</span>
            </div>
            <Note>{`${share(next)}，${fmtClock(Date.parse(next.start))}–${fmtClock(Date.parse(next.end))}`}</Note>
          </>
        ) : (
          <Quiet>没有下一个预约</Quiet>
        )}
      </Cell>
      <Cell name="开始时会清走">
        {clears.length > 0 ? (
          <>
            <div className="text-lg leading-tight font-semibold">{`${clears.length} 个 DevPod`}</div>
            <Note>{`${whose.join("、")}，${fmtClock(Date.parse(clears[0].at))} 休眠`}</Note>
          </>
        ) : (
          <Quiet>—</Quiet>
        )}
      </Cell>
    </div>
  );
}
