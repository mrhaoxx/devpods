// A machine's tile (design 2026-11-30): its name and a cell per card,
// coloured by whose it is (its cores as a bar when it has none); its
// timeline shows on hover and stays pinned after a click.
import * as Popover from "@radix-ui/react-popover";
import { memo, useEffect, useRef, useState } from "react";
import type { ClusterMachine } from "../../data/api";
import { cellsOf, partColour, partsOf, type Part } from "./cells";
import { MachineTimeline } from "./MachineTimeline";

const HATCH = "bg-[repeating-linear-gradient(45deg,var(--color-idle)_0_1.5px,transparent_1.5px_3px)]";
const look = (p: Part) => (p.kind === "busy" ? HATCH : p.kind === "free" ? "border border-line-strong" : "");

export const tileLabel = (m: ClusterMachine) =>
  `${m.name}${m.readOnly ? " · 只看" : ""} · ` + (m.gpuTotal > 0 ? `空 ${m.gpu}/${m.gpuTotal} 卡` : `空 ${+m.cpu.toFixed(1)}/${+m.cpuTotal.toFixed(1)} 核`);

// one tile among hundreds: drawn again only when its own props change (its machine, open or pinned)
export const MachineTile = memo(function MachineTile({
  id,
  m,
  label,
  open,
  pinned,
  now,
  admin,
  onHover,
  onPin,
  onClose,
}: {
  id: string;
  m: ClusterMachine;
  label: string; // its name as the tile says it (the group's common beginning left out)
  open: boolean;
  pinned: boolean;
  now: number;
  admin: boolean;
  onHover: (id: string, on: boolean) => void;
  onPin: (id: string) => void;
  onClose: (id: string) => void;
}) {
  const cells = cellsOf(m);
  const anchor = useRef<HTMLButtonElement>(null);
  // whose its cards (its cores) are: changed since the look before, the
  // tile is outlined for a moment — not on the first look
  const hands = partsOf(m)
    .map((p) => `${p.kind}:${p.owner ?? ""}:${p.amount}`)
    .join("|");
  const was = useRef(hands);
  const [ring, setRing] = useState(false);
  useEffect(() => {
    if (was.current === hands) return;
    was.current = hands;
    setRing(true);
    const t = setTimeout(() => setRing(false), 1800);
    return () => clearTimeout(t);
  }, [hands]);
  const free = m.gpuTotal > 0 ? m.gpu : +m.cpu.toFixed(1);
  const coresUsed = m.cpuTotal > 0 ? Math.round(((m.cpuTotal - m.cpu) / m.cpuTotal) * 100) : 0;
  return (
    <Popover.Root open={open} onOpenChange={(o) => !o && onClose(id)}>
      <Popover.Anchor asChild>
        <button
          ref={anchor}
          type="button"
          aria-label={tileLabel(m)}
          aria-haspopup="dialog"
          aria-expanded={open}
          onMouseEnter={() => onHover(id, true)}
          onMouseLeave={() => onHover(id, false)}
          onFocus={() => onHover(id, true)}
          onBlur={() => onHover(id, false)}
          onClick={() => onPin(id)}
          className={`w-[92px] rounded-[7px] border bg-surface px-1.5 pt-1 pb-1.5 text-left hover:border-accent ${pinned ? "border-accent" : "border-line"} ${ring ? "tile-ring" : ""} ${m.readOnly ? "opacity-60" : ""}`}
        >
          <span className="mono flex items-baseline justify-between gap-1 text-[11px]">
            <span className="min-w-0 truncate font-semibold" title={m.name}>
              {label}
            </span>
            <span className="shrink-0 text-faint">{m.readOnly ? "只看" : `空 ${free}`}</span>
          </span>
          {cells.length > 0 ? (
            <>
              <span className="mt-1 grid grid-cols-4 gap-[3px]">
                {cells.map((c, i) => (
                  <span key={i} className={`cell-fade aspect-square rounded-[3px] ${look(c)}`} style={{ background: partColour(c) }} />
                ))}
              </span>
              <span aria-label="核" data-used={coresUsed} className="mt-1.5 block h-[3px] overflow-hidden rounded-sm bg-sunk">
                <span className="limit-fill block h-full bg-idle" style={{ width: `${coresUsed}%` }} />
              </span>
            </>
          ) : (
            <span className="mt-1 flex h-1.5 overflow-hidden rounded-sm bg-sunk">
              {partsOf(m)
                .filter((p) => p.kind !== "free")
                .map((p, i) => (
                  <span key={i} className={look(p)} style={{ width: `${(p.amount / Math.max(1, m.cpuTotal)) * 100}%`, background: partColour(p) }} />
                ))}
            </span>
          )}
        </button>
      </Popover.Anchor>
      <Popover.Portal>
        <Popover.Content
          aria-label={`${m.name} 时间线`}
          side="bottom"
          align="start"
          sideOffset={6}
          collisionPadding={12}
          // hovered, it leaves the focus where it is; pinned, the focus goes in (its links)
          onOpenAutoFocus={(e) => !pinned && e.preventDefault()}
          // a press on its own tile is not "outside": the tile's click pins and lets go
          onInteractOutside={(e) => anchor.current?.contains(e.target as Node) && e.preventDefault()}
          className="relative z-50 max-h-[var(--radix-popover-content-available-height)] overflow-auto rounded-lg border border-line-strong bg-surface p-3 shadow-xl"
        >
          <MachineTimeline m={m} now={now} admin={admin} />
          {pinned && (
            <Popover.Close aria-label="关闭" className="absolute top-2 right-2 rounded px-1.5 text-muted hover:bg-sunk hover:text-ink">
              ✕
            </Popover.Close>
          )}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
});
