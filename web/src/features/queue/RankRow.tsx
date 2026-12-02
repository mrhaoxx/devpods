// A rank, live (design 2026-12-01): a rank is a DevPod, and its telemetry
// is already pushed — its cards' use and memory over the last minute, as
// two small graphs with the latest said. Shown to whoever the DevPod's
// telemetry is shown to today (its owner, collaborators, admins: the
// stream says nothing of it to anyone else); where there is none — off,
// not theirs, no cards — nothing is drawn.
import type { LiveItem } from "../../data/types";
import { useLiveEnabled, useLiveRow } from "../../data/live/hooks";
import { devpodsStream } from "../../data/live/streams";
import { keyOf } from "../../data/cluster";
import { Sparkline } from "../../design/Sparkline";
import { fmtBytes } from "../../lib/format";

const MiB = 2 ** 20; // the stream says cards' memory in MiB (GPULive)
const mean = (xs: number[]) => (xs.length ? xs.reduce((a, b) => a + b, 0) / xs.length : 0);
const sum = (xs: number[]) => xs.reduce((a, b) => a + b, 0);

export function RankLive({ cluster, devpod }: { cluster?: string; devpod: string }) {
  const enabled = useLiveEnabled();
  const { row } = useLiveRow<LiveItem>(enabled ? devpodsStream("mine") : null, keyOf({ cluster, name: devpod }));
  const cards = row?.value.gpu ?? [];
  if (!row || cards.length === 0) return null;
  const util = Math.round(mean(cards.map((g) => g.util)));
  const used = sum(cards.map((g) => g.memUsed));
  const total = sum(cards.map((g) => g.memTotal));
  const utils = row.history.map((h) => (h.value.gpu?.length ? mean(h.value.gpu.map((g) => g.util)) : null));
  const mems = row.history.map((h) => (h.value.gpu?.length ? sum(h.value.gpu.map((g) => g.memUsed)) : null));
  return (
    <span role="group" aria-label={`${devpod} 实时`} className="inline-flex items-center gap-3 text-[11px] text-muted">
      <span className="inline-flex items-center gap-1.5">
        <Sparkline values={utils} max={100} width={72} height={16} className="text-run" />
        <span className="mono tabular-nums">{`GPU ${util}%`}</span>
      </span>
      <span className="inline-flex items-center gap-1.5">
        <Sparkline values={mems} max={total || undefined} width={72} height={16} className="text-[var(--chart-1)]" />
        <span className="mono tabular-nums">{`显存 ${fmtBytes(used * MiB)}/${fmtBytes(total * MiB)}`}</span>
      </span>
    </span>
  );
}
