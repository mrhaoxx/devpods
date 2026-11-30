// A machine's tile (design 2026-11-30): its name and a cell per card,
// coloured by whose it is (its cores as a bar when it has none); its
// timeline shows on hover and stays pinned after a click.
import * as Popover from "@radix-ui/react-popover";
import { memo, useRef } from "react";
import type { ClusterMachine } from "../../data/api";
import { cellsOf, partColour, partsOf, type Part } from "./cells";
import { MachineTimeline } from "./MachineTimeline";

const HATCH = "bg-[repeating-linear-gradient(45deg,var(--color-idle)_0_1.5px,transparent_1.5px_3px)]";
const look = (p: Part) => (p.kind === "busy" ? HATCH : p.kind === "free" ? "border border-line-strong" : "");

export const tileLabel = (m: ClusterMachine) => (m.gpuTotal > 0 ? `${m.name} · 空 ${m.gpu}/${m.gpuTotal} 卡` : `${m.name} · 空 ${+m.cpu.toFixed(1)}/${+m.cpuTotal.toFixed(1)} 核`);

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
          className={`w-[52px] rounded-[5px] border bg-surface px-1 pt-0.5 pb-1 text-left hover:border-accent ${pinned ? "border-accent" : "border-line"}`}
        >
          <span className="mono block truncate text-[10px] text-faint" title={m.name}>
            {label}
          </span>
          {cells.length > 0 ? (
            <span className="grid grid-cols-[repeat(4,8px)] gap-[2px]">
              {cells.map((c, i) => (
                <span key={i} className={`size-2 rounded-[1.5px] ${look(c)}`} style={{ background: partColour(c) }} />
              ))}
            </span>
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
