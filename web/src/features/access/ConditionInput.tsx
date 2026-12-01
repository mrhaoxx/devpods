// The box a condition is written in — the access rules', the grants' and a
// token's own rules alike — offering, as it is typed, what may come next:
// a field, an operator, the names there are of that field, a joiner.
// ↑ ↓ choose, Enter or Tab takes, Esc puts the list away.
import { useLayoutEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { previewTokenRules } from "../../data/api";
import { ALL_FIELDS, complete, type Field, type Words } from "./conditionComplete";

/** useMachineWords: the clusters, partitions and machines there are for the caller, to offer as a condition is typed. */
export function useMachineWords(enabled = true): Words {
  const q = useQuery({ queryKey: ["token-preview", "[]"], queryFn: () => previewTokenRules([]), staleTime: 60_000, retry: false, enabled });
  const cs = q.data?.clusters ?? [];
  return {
    cluster: cs.map((c) => c.name).filter(Boolean),
    partition: [...new Set(cs.flatMap((c) => c.partitions))].sort(),
    machine: [...new Set(cs.flatMap((c) => c.machines.map((m) => m.name)))],
  };
}

export function ConditionInput({
  value,
  onChange,
  words,
  fields = ALL_FIELDS,
  everyone = false,
  label = "条件",
  rows = 2,
  placeholder,
}: {
  value: string;
  onChange: (v: string) => void;
  words: Words;
  fields?: Field[];
  everyone?: boolean;
  label?: string;
  rows?: number;
  placeholder?: string;
}) {
  const box = useRef<HTMLTextAreaElement>(null);
  const [caret, setCaret] = useState(value.length);
  const [focused, setFocused] = useState(false);
  const [away, setAway] = useState(false); // put away with Esc, until the text changes
  const [active, setActive] = useState(0);
  const place = useRef<number | null>(null); // where the caret goes once the taken text is in
  useLayoutEffect(() => {
    if (place.current !== null && box.current) {
      box.current.setSelectionRange(place.current, place.current);
      place.current = null;
    }
  }, [value]);
  const c = complete(value, Math.min(caret, value.length), words, fields, everyone);
  const open = focused && !away && c.options.length > 0;
  const at = Math.min(active, c.options.length - 1);
  const take = (i: number) => {
    const o = c.options[i];
    if (!o) return;
    const next = value.slice(0, c.from) + o.insert + value.slice(c.to);
    place.current = c.from + o.insert.length;
    setCaret(place.current);
    setActive(0);
    onChange(next);
  };
  const sync = () => box.current && setCaret(box.current.selectionStart ?? value.length);
  return (
    <div className="relative">
      <textarea
        ref={box}
        aria-label={label}
        aria-autocomplete="list"
        aria-expanded={open}
        role="combobox"
        aria-controls={open ? `${label}-options` : undefined}
        className="mono w-full rounded border border-line bg-surface px-2 py-1"
        rows={rows}
        spellCheck={false}
        placeholder={placeholder}
        value={value}
        onChange={(ev) => {
          setCaret(ev.target.selectionStart ?? ev.target.value.length);
          setAway(false);
          setActive(0);
          onChange(ev.target.value);
        }}
        onKeyUp={sync}
        onClick={sync}
        onFocus={() => (setFocused(true), sync())}
        onBlur={() => setFocused(false)}
        onKeyDown={(ev) => {
          if (!open) return;
          if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
            ev.preventDefault();
            setActive((at + (ev.key === "ArrowDown" ? 1 : c.options.length - 1)) % c.options.length);
          } else if (ev.key === "Enter" || ev.key === "Tab") {
            ev.preventDefault();
            take(at);
          } else if (ev.key === "Escape") {
            ev.preventDefault();
            ev.stopPropagation();
            setAway(true);
          }
        }}
      />
      {open && (
        <ul id={`${label}-options`} role="listbox" aria-label={`${label}的补全`} className="absolute top-full right-0 left-0 z-30 mt-0.5 max-h-56 overflow-auto rounded border border-line bg-surface py-0.5 shadow-md">
          {c.options.map((o, i) => (
            <li
              key={o.text}
              role="option"
              aria-selected={i === at}
              // mousedown, not click: the box keeps the focus
              onMouseDown={(ev) => {
                ev.preventDefault();
                take(i);
              }}
              onMouseEnter={() => setActive(i)}
              className={`flex cursor-pointer items-baseline gap-3 px-2 py-0.5 ${i === at ? "bg-accent-soft text-accent" : ""}`}
            >
              <span className="mono">{o.text}</span>
              <span className="ml-auto text-[11px] text-faint">{o.kind}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
