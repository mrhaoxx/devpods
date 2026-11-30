// The job pages' filters, as the DevPod table's: a filter box (jobFilter.ts)
// and the state chips — several at once, none: every state. One list, no
// tabs to switch between.
import type { JobState } from "../../data/api";
import { Chip } from "../../design/Chip";
import { FilterBox } from "../../design/FilterBox";
import { STATE_CHIPS } from "./jobFilter";

export function JobFilterBar({
  q,
  chips,
  counts,
  placeholder,
  onQ,
  onChips,
}: {
  q: string;
  chips: string[];
  counts?: Partial<Record<JobState, number>>;
  placeholder: string;
  onQ: (q: string) => void;
  onChips: (chips: string[]) => void;
}) {
  return (
    <>
      <FilterBox value={q} onChange={onQ} placeholder={placeholder} />
      {STATE_CHIPS.map(([id, label, states]) => (
        <Chip
          key={id}
          active={chips.includes(id)}
          count={counts ? states.reduce((n, s) => n + (counts[s] ?? 0), 0) : undefined}
          onClick={() => onChips(chips.includes(id) ? chips.filter((x) => x !== id) : [...chips, id])}
        >
          {label}
        </Chip>
      ))}
    </>
  );
}
