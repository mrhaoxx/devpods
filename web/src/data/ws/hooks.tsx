// The socket's hooks (design 2026-12-01). A page keeps reading its data
// from the query cache; useTopic has a subscription's answers written
// there, so every component reads what it reads, an action's
// invalidateQueries still works, and with the socket away the query polls
// as it always did.
import { createContext, useCallback, useContext, useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import type { Socket, SocketStatus } from "./socket";

const SocketContext = createContext<Socket | null>(null);

/** SocketProvider: the console's socket (null: none — pages poll). */
export function SocketProvider({ socket, children }: { socket: Socket | null; children: ReactNode }) {
  return <SocketContext.Provider value={socket}>{children}</SocketContext.Provider>;
}

export const useSocket = () => useContext(SocketContext);

const never = () => () => {};

function useStatus(socket: Socket | null): SocketStatus {
  const sub = useCallback((fn: () => void) => (socket ? socket.onStatus(fn) : () => {}), [socket]);
  return useSyncExternalStore(socket ? sub : never, () => (socket ? socket.status() : "off"));
}

/** useTopic writes each answer of a subscription into the query cache at
 *  `queryKey` (through `into`; default: the answer takes its place), while
 *  `enabled`. `fed`: the subscription has had an answer since the socket
 *  last opened and is still live — the query need not ask for itself. */
export function useTopic<T>(o: {
  topic: string;
  params: unknown;
  queryKey: readonly unknown[];
  enabled?: boolean;
  into?: (answer: T, old: unknown) => unknown;
}): { fed: boolean } {
  const socket = useSocket();
  const qc = useQueryClient();
  const status = useStatus(socket);
  const enabled = o.enabled ?? true;
  const params = JSON.stringify(o.params ?? {});
  const key = JSON.stringify(o.queryKey);
  // which subscription was last answered: "fed" is of the one now asked
  const [answered, setAnswered] = useState("");
  const into = useRef(o.into);
  into.current = o.into;
  const want = `${o.topic}\n${params}\n${key}`;
  useEffect(() => {
    if (!socket || !enabled) return;
    const queryKey = JSON.parse(key) as unknown[];
    let live = true;
    const off = socket.subscribe(o.topic, JSON.parse(params), {
      onData: (data) => {
        if (!live) return;
        qc.setQueryData(queryKey, (old: unknown) => (into.current ? into.current(data as T, old) : data));
        setAnswered(want);
      },
      onError: () => live && setAnswered(""),
    });
    return () => {
      live = false;
      off();
    };
  }, [socket, enabled, o.topic, params, key, want, qc]);
  // away, what it had is no longer kept current: the query asks again
  useEffect(() => {
    if (status !== "live") setAnswered("");
  }, [status]);
  return { fed: enabled && status === "live" && answered === want };
}

/** useSocketStatus: the socket's state, and — while it is not live — how
 *  old what it last said is, counted up each second. */
export function useSocketStatus(): { status: SocketStatus; ageMs: number } {
  const socket = useSocket();
  const status = useStatus(socket);
  const [, tick] = useState(0);
  const away = status === "reconnecting";
  useEffect(() => {
    if (!away) return;
    const t = setInterval(() => tick((n) => n + 1), 1000);
    return () => clearInterval(t);
  }, [away]);
  const heard = socket?.lastHeard() ?? 0;
  return { status, ageMs: away && heard > 0 ? Math.max(0, Date.now() - heard) : 0 };
}

/** useServerNow: the time by the console's clock (this one's, corrected by
 *  what the socket last learnt of the difference). */
export function useServerNow(): () => number {
  const socket = useSocket();
  return useCallback(() => Date.now() + (socket?.offset() ?? 0), [socket]);
}
