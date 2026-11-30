// One square a machine (design 2026-11-30): brighter the more of it is
// free; its title says which machine and how much; one picked for a job
// outlined.

export type MachineSquare = { key: string; free: number; total: number; title: string; picked?: boolean };

/** shade: all free, half or more, some, none. */
const shade = (free: number, total: number) => (total <= 0 || free <= 0 ? 0 : free >= total ? 1 : free * 2 >= total ? 0.6 : 0.3);

export function MachineSquares({ items, label }: { items: MachineSquare[]; label: string }) {
  return (
    <ul aria-label={label} className="mt-1 flex max-w-[280px] flex-wrap gap-[3px]">
      {items.map((s) => {
        const o = shade(s.free, s.total);
        return (
          <li
            key={s.key}
            title={s.title}
            aria-current={s.picked || undefined}
            className={`relative h-3 w-3 rounded-[2px] bg-sunk ${s.picked ? "outline outline-2 outline-offset-1 outline-accent" : ""}`}
          >
            {o > 0 && <span className="absolute inset-0 rounded-[2px] bg-run" style={{ opacity: o }} />}
          </li>
        );
      })}
    </ul>
  );
}
