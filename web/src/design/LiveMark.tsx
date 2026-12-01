// The live mark (design 2026-12-01): said only when what a page shows is
// NOT kept current by the socket — connecting, or away with the age of
// what is shown — once, top right, never flashing. Kept current it says
// nothing (the user, 2026-12-01), as where there is no socket: the page
// asks for itself as it always did.
import { useSocketStatus } from "../data/ws/hooks";

/** age: how old, exactly, as a clock (0:12, 1:12): its shape steady as it counts up. */
function age(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/** fed: the page's topic has answered since the socket last opened. */
export function LiveMark({ fed }: { fed: boolean }) {
  const { status, ageMs } = useSocketStatus();
  if (status === "off") return null;
  if (status === "live" && fed) return null; // kept current: nothing to say
  if (status === "reconnecting")
    return (
      <span role="status" data-live="away" className="inline-flex shrink-0 items-center gap-1.5 rounded-full bg-warm-soft px-2 py-0.5 text-xs text-warm">
        <span aria-hidden="true" className="inline-block size-[7px] rounded-full bg-warm" />
        {ageMs > 0 ? (
          <>
            重连中 · <span className="mono tabular-nums">{age(ageMs)}</span> 前的数据
          </>
        ) : (
          "重连中"
        )}
      </span>
    );
  return (
    <span role="status" data-live="connecting" className="inline-flex shrink-0 items-center gap-1.5 rounded-full bg-idle-soft px-2 py-0.5 text-xs text-muted">
      连接中…
    </span>
  );
}
