// BulkBar: what may be done to the rows picked in a list — one bar, the
// same for every list (the tables' and the job list's): over the bottom of
// the window, saying how many are picked, the actions, and 取消选择 (Esc).
import { useEffect, type ReactNode } from "react";

export function BulkBar({ count, onClear, children }: { count: number; onClear(): void; children?: ReactNode }) {
  // Esc lets go of the picked rows — unless a dialog or a menu is open (it is theirs)
  useEffect(() => {
    if (count === 0) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.defaultPrevented && !document.querySelector('[role="dialog"],[role="menu"],[role="alertdialog"]')) onClear();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [count, onClear]);
  if (count === 0) return null;
  return (
    <div className="pointer-events-none fixed inset-x-0 bottom-4 z-40 flex justify-center px-3">
      <div
        role="toolbar"
        aria-label="批量操作"
        className="pointer-events-auto flex max-w-full flex-wrap items-center gap-2 rounded-lg border border-line bg-surface px-3 py-1.5 text-xs shadow-lg"
      >
        <span className="font-medium text-accent">已选 {count}</span>
        {children}
        <button type="button" onClick={onClear} title="Esc" className="ml-2 text-muted hover:text-ink">
          取消选择
        </button>
      </div>
    </div>
  );
}
