// A job's output, shown in a terminal (design 2026-12-02): xterm draws it
// — colours, a progress bar redrawn in place, a line far wider than the
// view — and keeps to the newest lines while the view is at its end,
// staying where it was moved to otherwise: following is whether the view is
// at the end, never guessed from how it was scrolled. What is shown is kept
// apart from the view (logFeed): another rank and back, another page and
// back, it is there at once.
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { SearchAddon } from "@xterm/addon-search";
import "@xterm/xterm/css/xterm.css";
import type { Job } from "../../data/api";
import { useSocket, useSocketStatus } from "../../data/ws/hooks";
import { Button } from "../../design/Button";
import { Chip } from "../../design/Chip";
import { Input } from "../../design/Form";
import { termTheme } from "../../lib/termTheme";
import { AllText, Feed, RankText, acquire, keptText, release, type FeedState, type LineEvent } from "./logFeed";

const PIECE = 256 << 10; // a piece of a kept log
const TAIL_LINES = 5000; // of a running rank, when opened
const SCROLLBACK = 50_000; // lines the terminal holds
const WIDE_COLS = 400; // 自动换行 off: lines this wide before the terminal wraps them
const RECONNECT_MS = 1000; // a followed stream that ended is asked for again after this
const BEHIND = "\x1b[2m⋯ 输出太快，中间有一些行没有显示 ⋯\x1b[0m\n";

type Found = { at: number; line: string };

const currentTheme = () => termTheme(document.documentElement.dataset.theme === "dark" ? "dark" : "light");
const decorations = () => {
  const t = currentTheme();
  return { matchBackground: t.selectionBackground, matchOverviewRuler: t.selectionBackground, activeMatchBackground: t.selectionBackground, activeMatchBorder: t.blue, activeMatchColorOverviewRuler: t.blue };
};

export function LogViewer({ job, rank, attempt }: { job: Job; rank: number | "all"; attempt: number }) {
  const attempts = job.attempts ?? 1;
  const earlier = attempt < attempts;
  // the console's socket, where it is live: a running job's output comes
  // over it; where it is not (none, away) the output has its own stream
  const socket = useSocket();
  const socketState = useSocketStatus().status;
  const socketLive = !!socket && socket.usable() && socketState !== "reconnecting";
  const ranks = useMemo(() => (rank === "all" ? (job.ranks ?? []).map((r) => r.rank) : [rank]), [rank, job.ranks]);
  const running = job.phase === "Running" || job.phase === "Starting";
  const rankLive = (r: number) => {
    const p = job.ranks?.find((x) => x.rank === r)?.phase;
    return !earlier && running && p !== "Succeeded" && p !== "Failed";
  };
  // live while any rank shown still runs (the job's end reloads what was kept)
  const live = ranks.some(rankLive);
  const url = useCallback((r: number) => `/api/jobs/${job.id}/logs?rank=${r}${earlier ? `&attempt=${attempt}` : ""}`, [job.id, earlier, attempt]);
  const single = rank === "all" ? null : rank;
  const many = ranks.length > 1;
  const [fromStart, setFromStart] = useState(false); // a running rank read from its start
  const rankKey = ranks.join(",");
  const transport = !live ? "kept" : socketLive ? "ws" : "sse";
  const key = `${job.id}|${rank}|${rankKey}|${attempt}|${transport}|${fromStart ? "start" : "tail"}`;

  // what is shown: the feed of this choice, kept or opened now
  const [feed, setFeed] = useState<Feed | null>(null);
  useEffect(() => {
    const f = acquire(key, (f) => openFeed(f));
    setFeed(f);
    return () => release(f);
    // openFeed reads what the key says
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  // how a feed is fed: the socket, the output's own stream, or what was kept
  const openFeed = (f: Feed): (() => void) => {
    let alive = true;
    if (transport === "ws" && socket) {
      const params = { id: job.id, ranks: many ? "all" : ranks[0], ...(fromStart ? {} : { tailLines: TAIL_LINES }) };
      let off = () => {};
      let again: ReturnType<typeof setTimeout> | undefined;
      let asked = 0;
      const ask = () => {
        // asked again (it ended, or was refused for now): it says its last lines again — they replace what was shown
        if (asked++ > 0) f.reset();
        const one = new RankText();
        const all = new AllText();
        off = socket.subscribe("job.output", params, {
          onData: () => {},
          onEvent: (event, text) => {
            const [kind, r] = event.split(".") as [LineEvent, string];
            f.write(many ? all.event(Number(r), kind, text) : one.event(kind, text));
          },
          // lines were dropped for a page that reads slower than the job prints: said where, and the output goes on
          onBehind: () => f.write(BEHIND),
          onError: () => {
            if (alive) again = setTimeout(ask, RECONNECT_MS);
          },
        });
        f.set({ loading: false });
      };
      ask();
      return () => {
        alive = false;
        clearTimeout(again);
        off();
      };
    }
    if (transport === "sse" && typeof EventSource !== "undefined") {
      const tail = fromStart ? "" : `&tailLines=${TAIL_LINES}`;
      const src = many ? `/api/jobs/${job.id}/logs?rank=all&follow=1&cr=1${tail}` : `${url(ranks[0])}&follow=1&cr=1${tail}`;
      let es: EventSource | undefined;
      let again: ReturnType<typeof setTimeout> | undefined;
      let opened = 0;
      const open = () => {
        es = new EventSource(src);
        const one = new RankText();
        const all = new AllText();
        const on = (r: number, kind: LineEvent) => (m: MessageEvent<string>) => f.write(many ? all.event(r, kind, m.data) : one.event(kind, m.data));
        es.onopen = () => {
          if (opened++ > 0) f.reset(); // opened again: its last lines replace what was shown
          f.set({ loading: false });
        };
        if (many) {
          for (const r of ranks) for (const k of ["line", "cr", "nl", "part"] as const) es.addEventListener(`${k}.${r}`, on(r, k) as EventListener);
        } else {
          es.onmessage = on(ranks[0], "line");
          for (const k of ["cr", "nl", "part"] as const) es.addEventListener(k, on(ranks[0], k) as EventListener);
        }
        // ended or dropped: ours to open again, while it is kept
        es.onerror = () => {
          es?.close();
          if (alive) again = setTimeout(open, RECONNECT_MS);
        };
      };
      open();
      return () => {
        alive = false;
        clearTimeout(again);
        es?.close();
      };
    }
    // kept: each rank's end, the ranks one after another
    void (async () => {
      for (const r of ranks) {
        try {
          // (a rank that ended while its job still runs is read from its Pod: its last lines)
          const res = await fetch(`${url(r)}&tail=${PIECE}&tailLines=${TAIL_LINES}`);
          if (!alive) return;
          if (!res.ok) {
            const body = (await res.json().catch(() => ({}))) as { message?: string };
            if (!many) f.set({ error: body.message ?? res.statusText });
            continue;
          }
          const text = await res.text();
          if (!alive) return;
          f.write(keptText(text, many ? r : null));
          if (!many) f.set({ part: { start: Number(res.headers.get("X-Log-Start") ?? 0), size: Number(res.headers.get("X-Log-Size") ?? text.length) } });
        } catch (e) {
          if (alive && !many) f.set({ error: String(e) });
        }
      }
      if (alive) f.set({ loading: false });
    })();
    return () => {
      alive = false;
    };
  };

  const state = useSyncExternalStore(feed?.watch ?? noWatch, feed?.state ?? noState);

  // the terminal: a fresh one for each feed, and for a feed written anew —
  // one emptied in place (reset) has its view moved by the browser, which
  // xterm takes for the person scrolling up: it would stop following
  const host = useRef<HTMLDivElement>(null);
  const pane = useRef<HTMLDivElement>(null);
  const term = useRef<Terminal | null>(null);
  const fit = useRef<FitAddon | null>(null);
  const search = useRef<SearchAddon | null>(null);
  const [follow, setFollow] = useState(true);
  const [wrap, setWrap] = useState(true); // as a terminal: the view's width (off: scrolled across)
  const [full, setFull] = useState(false);
  const layout = useCallback(() => {
    const t = term.current;
    const f = fit.current;
    const h = host.current;
    if (!t || !f || !h) return;
    if (wrap) {
      h.style.width = "";
      f.fit();
      return;
    }
    // 自动换行 off: a wide terminal, the view scrolled across it
    h.style.width = "";
    const d = f.proposeDimensions();
    if (!d) return;
    const cell = h.clientWidth / Math.max(d.cols, 1);
    const cols = Math.max(d.cols, WIDE_COLS);
    h.style.width = `${Math.ceil(cols * cell)}px`;
    t.resize(cols, d.rows);
  }, [wrap]);
  const layoutNow = useRef(layout);
  layoutNow.current = layout;
  const earlierNow = useRef<() => void>(() => {});

  // the feed in a terminal: all it said, at its end; then what it says, as
  // it says it; said anew, a new terminal with all of it, as far from the
  // end as the view was
  useEffect(() => {
    const el = host.current;
    if (!el || !feed) return;
    let t: Terminal | null = null;
    let undo = () => {};
    const mount = (fromEnd: number) => {
      undo();
      const nt = new Terminal({
        convertEol: true,
        disableStdin: true,
        cursorBlink: false,
        cursorStyle: "bar",
        cursorInactiveStyle: "none",
        scrollback: SCROLLBACK,
        fontSize: 12,
        lineHeight: 1.1,
        fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
        theme: currentTheme(),
      });
      const f = new FitAddon();
      const s = new SearchAddon();
      nt.loadAddon(f);
      nt.loadAddon(s);
      nt.open(el);
      t = nt;
      term.current = nt;
      fit.current = f;
      search.current = s;
      layoutNow.current();
      const atEnd = () => nt.buffer.active.viewportY >= nt.buffer.active.baseY;
      const subs = [
        nt.onScroll(() => {
          setFollow(atEnd());
          // its top in sight: the piece before comes too
          if (nt.buffer.active.viewportY === 0 && nt.buffer.active.baseY > 0) earlierNow.current();
        }),
        nt.onWriteParsed(() => setFollow(atEnd())),
        s.onDidChangeResults((r) => setHits(r ? { index: r.resultIndex, count: r.resultCount } : null)),
      ];
      const mo = new MutationObserver(() => (nt.options.theme = currentTheme()));
      mo.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
      nt.write(feed.text(), () => {
        if (fromEnd <= 0) nt.scrollToBottom();
        else nt.scrollToLine(Math.max(0, nt.buffer.active.baseY - fromEnd));
        setFollow(atEnd());
      });
      undo = () => {
        mo.disconnect();
        for (const d of subs) d.dispose();
        nt.dispose();
      };
    };
    mount(0);
    setHits(null);
    const off = feed.view({
      write: (s) => t?.write(s),
      reset: () => {
        const b = t?.buffer.active;
        mount(b ? b.baseY - b.viewportY : 0);
      },
    });
    return () => {
      off();
      undo();
      term.current = null;
      fit.current = null;
      search.current = null;
    };
  }, [feed]);

  // sized to its pane, whenever that changes
  useEffect(() => {
    layout();
    const el = pane.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => layout());
    ro.observe(el);
    return () => ro.disconnect();
  }, [layout, full, state.error]);

  // an earlier piece of a kept log, put before what is shown
  const loadingEarlier = useRef(false);
  const loadEarlier = useCallback(async () => {
    const part = feed?.state().part;
    if (!feed || single === null || !part || part.start <= 0 || loadingEarlier.current) return;
    loadingEarlier.current = true;
    try {
      const res = await fetch(`${url(single)}&before=${part.start}&bytes=${PIECE}`);
      if (!res.ok) return;
      const text = await res.text();
      feed.reset(text + feed.text(), { start: Number(res.headers.get("X-Log-Start") ?? 0), size: part.size });
    } finally {
      loadingEarlier.current = false;
    }
  }, [feed, single, url]);
  earlierNow.current = () => void loadEarlier();

  // search: in what the terminal holds; the whole log on the server
  const [query, setQuery] = useState("");
  const [hits, setHits] = useState<{ index: number; count: number } | null>(null);
  const [found, setFound] = useState<{ query: string; matches: Found[]; more: boolean } | null>(null);
  const find = (q: string, back = false, incremental = false) => {
    const s = search.current;
    if (!s) return;
    if (!q) {
      s.clearDecorations();
      setHits(null);
      return;
    }
    const opts = { incremental, decorations: decorations() };
    if (back) s.findPrevious(q, opts);
    else s.findNext(q, opts);
  };
  const partial = (state.part !== null && state.part.start > 0) || state.dropped || (live && !fromStart);
  const searchAll = async () => {
    if (single === null || !query) return;
    const was = feed;
    const res = await fetch(`${url(single)}&grep=${encodeURIComponent(query)}`);
    if (!res.ok) return;
    const body = (await res.json()) as { matches: Found[]; more: boolean };
    if (feed === was) setFound({ query, ...body });
  };
  // a found line of a kept log: the piece around it, the line found in it
  const jump = async (m: Found) => {
    const part = state.part;
    if (!feed || single === null || !part) return;
    const res = await fetch(`${url(single)}&before=${Math.min(part.size, m.at + PIECE / 2)}&bytes=${PIECE}`);
    if (!res.ok) return;
    const text = await res.text();
    feed.reset(text, { start: Number(res.headers.get("X-Log-Start") ?? 0), size: part.size });
    setTimeout(() => search.current?.findNext(m.line, { decorations: decorations() }), 50);
  };

  return (
    <div className={full ? "fixed inset-0 z-50 flex flex-col bg-surface" : "flex h-full min-h-0 flex-col"}>
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-1.5 text-xs">
        <Input
          aria-label="在输出里搜索"
          placeholder="搜索"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setFound(null);
            find(e.target.value, false, true);
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") find(query, e.shiftKey);
          }}
          className="mono !h-7 !w-44 text-xs"
        />
        {query && (
          <>
            <span className="text-muted">{hits && hits.count > 0 ? `${hits.index + 1} / ${hits.count} 处` : "没有找到"}</span>
            <Button onClick={() => find(query, true)} disabled={!hits?.count} aria-label="上一处">
              ↑
            </Button>
            <Button onClick={() => find(query)} disabled={!hits?.count} aria-label="下一处">
              ↓
            </Button>
            {partial && single !== null && (
              <Button onClick={() => void searchAll()} title="只加载了一部分输出：在服务器上搜索整个日志">
                搜索整个日志
              </Button>
            )}
          </>
        )}
        <span className="flex-1" />
        <Chip
          active={follow}
          onClick={() => {
            term.current?.scrollToBottom();
            setFollow(true);
          }}
        >
          跟随最新
        </Chip>
        <Chip active={wrap} onClick={() => setWrap(!wrap)}>
          自动换行
        </Chip>
        <Button onClick={() => setFull(!full)}>{full ? "退出全屏" : "全屏"}</Button>
        {single !== null && (
          <a href={url(single)} download={`${job.id}-${earlier ? `attempt-${attempt}-` : ""}rank-${single}.log`} className="text-accent hover:underline">
            下载
          </a>
        )}
      </div>
      {found && (
        <div className="relative max-h-40 overflow-auto border-b border-line bg-paper px-3 py-1.5 text-[11px]" role="list" aria-label="整个日志里的结果">
          <div className="mb-1 text-muted">
            整个日志里 {found.matches.length}
            {found.more ? "+" : ""} 处「{found.query}」{state.part ? "：点一行跳到那里" : ""}
          </div>
          {found.matches.map((m) => (
            <button key={m.at} type="button" role="listitem" onClick={() => void jump(m)} className="mono block w-full truncate text-left hover:bg-sunk">
              {m.line}
            </button>
          ))}
        </div>
      )}
      {(state.part?.start ?? 0) > 0 || (live && !fromStart && !state.loading) || state.dropped ? (
        <div className="flex flex-wrap gap-x-4 border-b border-line px-3 py-1 text-[11px]">
          {state.part && state.part.start > 0 && (
            <button type="button" onClick={() => void loadEarlier()} className="text-accent hover:underline">
              加载更早的输出（还有 {fmtBytes(state.part.start)}；滚到最上面也会加载）
            </button>
          )}
          {live && !fromStart && !state.loading && (
            <button type="button" onClick={() => setFromStart(true)} className="text-faint hover:underline">
              显示的是最后 {TAIL_LINES} 行起的输出：点这里从头加载
            </button>
          )}
          {state.dropped && <span className="text-faint">更早的输出已省略（下载可看全部）</span>}
        </div>
      ) : null}
      {state.error ? (
        <p className="p-3 text-xs text-muted">{state.error}</p>
      ) : (
        <div ref={pane} role="log" aria-label="输出" className="relative min-h-24 flex-1 overflow-x-auto overflow-y-hidden bg-paper">
          <div ref={host} data-wrap={wrap ? "on" : "off"} className="h-full py-1 pl-2" />
          {state.empty && (
            <div className="pointer-events-none absolute inset-0 p-3 text-xs text-faint">{state.loading ? (live ? "等待输出…" : "加载中…") : live ? "等待输出…" : "（没有输出）"}</div>
          )}
        </div>
      )}
    </div>
  );
}

const noWatch = () => () => {};
const noState = () => idle;
const idle: FeedState = { loading: true, error: "", dropped: false, part: null, empty: true, version: 0 };

function fmtBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${Math.round(n / (1 << 10))} KB`;
  return `${n} B`;
}
