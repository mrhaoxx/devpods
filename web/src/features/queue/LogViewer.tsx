// A job's output, shown as a terminal would (design 2026-11-29): colours,
// a line redrawn in place, all ranks together or one — only the lines in
// sight rendered, a kept log loaded a piece at a time from its end, a
// running rank followed from its last lines; searched in what is loaded,
// or the whole log on the server.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { Job } from "../../data/api";
import { useSocket, useSocketStatus } from "../../data/ws/hooks";
import { Button } from "../../design/Button";
import { Chip } from "../../design/Chip";
import { Input } from "../../design/Form";
import { LineBuffer, markSpans, type Line, type LineEvent, type Span } from "./logLines";

const PIECE = 256 << 10; // a piece of a kept log
const TAIL_LINES = 5000; // of a running rank, when opened
const LINE_H = 18;
const WRAPPED_MAX = 2000; // wrapped lines are not windowed: only the last so many
const RECONNECT_MS = 1000; // a followed stream that ended is opened again after this
const RANK_COLOURS = Array.from({ length: 8 }, (_, i) => `var(--chart-${i + 1})`); // the theme's series colours

type Found = { at: number; line: string };

const spanStyle = (s: Span): React.CSSProperties | undefined =>
  s.fg || s.bg || s.bold || s.dim || s.italic || s.underline || s.hit
    ? {
        color: s.hit ? "var(--term-hit-fg)" : s.fg,
        background: s.hit ? "var(--term-hit-bg)" : s.bg,
        fontWeight: s.bold ? 600 : undefined,
        opacity: s.dim ? 0.65 : undefined,
        fontStyle: s.italic ? "italic" : undefined,
        textDecoration: s.underline ? "underline" : undefined,
      }
    : undefined;

function Row({ line, prefix, query, current, wrap }: { line: Line; prefix: boolean; query: string; current: boolean; wrap: boolean }) {
  const spans = markSpans(line.spans, query);
  return (
    <div
      data-line={line.id}
      className={wrap ? "whitespace-pre-wrap break-all" : "whitespace-pre"}
      style={{ minHeight: LINE_H, height: wrap ? undefined : LINE_H, background: current ? "var(--term-current)" : undefined }}
    >
      {prefix && (
        <span style={{ color: RANK_COLOURS[line.rank % RANK_COLOURS.length], userSelect: "none" }}>
          {line.rank}
          {"│ "}
        </span>
      )}
      {spans.map((s, i) => (
        <span key={i} style={spanStyle(s)}>
          {s.text}
        </span>
      ))}
    </div>
  );
}

export function LogViewer({ job, rank, attempt }: { job: Job; rank: number | "all"; attempt: number }) {
  const attempts = job.attempts ?? 1;
  const earlier = attempt < attempts;
  // the console's socket, where it is live: a running job's output comes
  // over it; where it is not (none, away) the output has its own stream,
  // as it always had
  const socket = useSocket();
  const socketState = useSocketStatus().status;
  // asked of the socket unless it is away (or the console never answered
  // one): not open yet, asking opens it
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

  const buf = useRef(new LineBuffer());
  const [, setTick] = useState(0);
  const raf = useRef(0);
  const bump = useCallback(() => {
    if (raf.current) return;
    raf.current = window.setTimeout(() => {
      raf.current = 0;
      setTick((t) => t + 1);
    }, 50);
  }, []);
  const box = useRef<HTMLDivElement>(null);
  const [scrollTop, setScrollTop] = useState(0);
  const [follow, setFollow] = useState(true);
  const [wrap, setWrap] = useState(false);
  const [full, setFull] = useState(false);
  const [query, setQuery] = useState("");
  const [cursor, setCursor] = useState(0);
  const [err, setErr] = useState("");
  const [loaded, setLoaded] = useState(false);
  // a kept log shown alone: where the loaded part is in it
  const [part, setPart] = useState<{ start: number; size: number } | null>(null);
  const [fromStart, setFromStart] = useState(false); // a running rank read from its start
  const [found, setFound] = useState<{ query: string; matches: Found[]; more: boolean } | null>(null);
  const loadingEarlier = useRef(false);
  const keep = useRef(0); // how far to scroll down after lines were put before
  const lastTop = useRef(0); // where it was scrolled to last: lower now means moved up
  const single = rank === "all" ? null : rank;
  const rankKey = ranks.join(",");

  // what is shown is loaded anew when it changes
  useEffect(() => {
    const b = new LineBuffer();
    buf.current = b;
    setErr("");
    setLoaded(false);
    setPart(null);
    setFound(null);
    setFollow(true);
    bump();
    let alive = true;
    if (live && socket && socketLive) {
      // over the console's socket (design 2026-12-01): the same events, no
      // connection of its own. It replays from the ranks' last lines each
      // time it is asked for: asked again (it ended, lines were dropped for
      // a page that fell behind), what was shown of it goes first.
      const many = ranks.length > 1;
      const params = { id: job.id, ranks: many ? "all" : ranks[0], ...(fromStart ? {} : { tailLines: TAIL_LINES }) };
      let off = () => {};
      let again = 0;
      let asked = 0;
      const ask = () => {
        if (asked++ > 0) {
          for (const r of ranks) b.clearRank(r);
          bump();
        }
        off = socket.subscribe("job.output", params, {
          onData: () => {},
          onEvent: (event, text) => {
            const [kind, r] = event.split(".");
            b.event(many ? Number(r) : ranks[0], kind as LineEvent, text);
            bump();
          },
          // lines were dropped for a page that reads slower than the job
          // prints: said where they are missing, and the output goes on (asked
          // for anew it would only fall behind again, opening its logs each time)
          onBehind: () => {
            for (const r of ranks) b.event(r, "line", "⋯ 输出太快，中间有一些行没有显示 ⋯");
            bump();
          },
          // ended, or refused for now: asked for again while this is still what is shown
          onError: () => {
            if (alive) again = window.setTimeout(ask, RECONNECT_MS);
          },
        });
      };
      ask();
      setLoaded(true);
      return () => {
        alive = false;
        window.clearTimeout(again);
        off();
      };
    }
    if (live && typeof EventSource !== "undefined") {
      // one stream: a rank's own, or — several ranks — all of them in one
      // (each event named with its rank), so a job of many ranks holds one
      // connection. It replays from the ranks' last lines each time it is
      // opened: opened again (it ended, the connection dropped), what was
      // shown of it goes first.
      const tail = fromStart ? "" : `&tailLines=${TAIL_LINES}`;
      const many = ranks.length > 1;
      const src = many ? `/api/jobs/${job.id}/logs?rank=all&follow=1&cr=1${tail}` : `${url(ranks[0])}&follow=1&cr=1${tail}`;
      let es: EventSource | undefined;
      let again = 0;
      let opened = 0;
      const open = () => {
        es = new EventSource(src);
        const on = (r: number, kind: LineEvent) => (m: MessageEvent<string>) => {
          b.event(r, kind, m.data);
          bump();
        };
        es.onopen = () => {
          if (opened++ > 0) {
            for (const r of ranks) b.clearRank(r);
            bump();
          }
          setLoaded(true);
        };
        if (many) {
          for (const r of ranks) for (const k of ["line", "cr", "nl", "part"] as const) es.addEventListener(`${k}.${r}`, on(r, k) as EventListener);
        } else {
          es.onmessage = on(ranks[0], "line");
          for (const k of ["cr", "nl", "part"] as const) es.addEventListener(k, on(ranks[0], k) as EventListener);
        }
        // ended or dropped: not the browser's own retry (it would not say
        // so), ours — while this is still what is shown
        es.onerror = () => {
          es?.close();
          if (alive) again = window.setTimeout(open, RECONNECT_MS);
        };
      };
      open();
      return () => {
        alive = false;
        window.clearTimeout(again);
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
            if (ranks.length === 1) setErr(body.message ?? res.statusText);
            continue;
          }
          const text = await res.text();
          if (!alive) return;
          b.push(r, text.endsWith("\n") || text === "" ? text : text + "\n");
          if (ranks.length === 1) setPart({ start: Number(res.headers.get("X-Log-Start") ?? 0), size: Number(res.headers.get("X-Log-Size") ?? text.length) });
        } catch (e) {
          if (alive && ranks.length === 1) setErr(String(e));
        }
      }
      if (alive) {
        setLoaded(true);
        bump();
      }
    })();
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job.id, rankKey, attempt, live, fromStart, socket, socketLive]);

  const all = buf.current.lines;
  const lines = wrap && all.length > WRAPPED_MAX ? all.slice(all.length - WRAPPED_MAX) : all;

  useEffect(() => {
    if (keep.current && box.current) {
      box.current.scrollTop += keep.current;
      keep.current = 0;
    }
  });
  // following: the newest line stays in sight
  useEffect(() => {
    if (follow && box.current) box.current.scrollTop = box.current.scrollHeight;
  });
  // what is loaded does not fill the box (nothing to scroll): the piece before is loaded too
  useEffect(() => {
    const el = box.current;
    if (el && el.clientHeight > 0 && el.scrollHeight <= el.clientHeight && part && part.start > 0) void loadEarlier();
  });

  // an earlier piece of a kept log, when its top comes in sight
  const loadEarlier = useCallback(async () => {
    if (single === null || !part || part.start <= 0 || loadingEarlier.current) return;
    loadingEarlier.current = true;
    const b = buf.current;
    try {
      const res = await fetch(`${url(single)}&before=${part.start}&bytes=${PIECE}`);
      if (!res.ok) return;
      const text = await res.text();
      if (buf.current !== b) return; // another rank or start is shown now
      const before = b.lines.length;
      b.prepend(single, text);
      const added = b.lines.length - before;
      setPart({ start: Number(res.headers.get("X-Log-Start") ?? 0), size: part.size });
      keep.current += added * LINE_H; // what was in sight stays, once the lines are in the page
      setTick((t) => t + 1);
    } finally {
      loadingEarlier.current = false;
    }
  }, [single, part, url, bump]);

  const onScroll = () => {
    const el = box.current;
    if (!el) return;
    setScrollTop(el.scrollTop);
    // moved up at all: let go at once — within the two lines' slack of the
    // end it would otherwise be pulled back down on every draw, against the
    // hand scrolling. Following begins again when the end is reached.
    const up = el.scrollTop < lastTop.current;
    lastTop.current = el.scrollTop;
    const atEnd = el.scrollTop + el.clientHeight >= el.scrollHeight - LINE_H * 2;
    if (up) {
      if (follow) setFollow(false);
    } else if (atEnd !== follow) setFollow(atEnd);
    if (el.scrollTop < LINE_H * 20) void loadEarlier();
  };

  // search in what is loaded
  const hits = useMemo(() => {
    if (!query) return [];
    const q = query.toLowerCase();
    const out: number[] = [];
    lines.forEach((l, i) => {
      if (l.text.toLowerCase().includes(q)) out.push(i);
    });
    return out;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [query, lines.length, buf.current.version]);
  const go = (n: number) => {
    if (hits.length === 0) return;
    const c = (n + hits.length) % hits.length;
    setCursor(c);
    setFollow(false);
    if (box.current) box.current.scrollTop = Math.max(0, hits[c] * LINE_H - box.current.clientHeight / 2);
  };
  // the whole log, on the server
  const partial = (part !== null && part.start > 0) || buf.current.dropped > 0 || (live && !fromStart);
  const searchAll = async () => {
    if (single === null || !query) return;
    const b = buf.current;
    const res = await fetch(`${url(single)}&grep=${encodeURIComponent(query)}`);
    if (!res.ok) return;
    const body = (await res.json()) as { matches: Found[]; more: boolean };
    if (buf.current === b) setFound({ query, ...body });
  };
  // a found line of a kept log: the piece around it
  const jump = async (m: Found) => {
    if (single === null || !part) return;
    const was = buf.current;
    const res = await fetch(`${url(single)}&before=${Math.min(part.size, m.at + PIECE / 2)}&bytes=${PIECE}`);
    if (!res.ok) return;
    const text = await res.text();
    if (buf.current !== was) return; // another rank or start is shown now
    const b = new LineBuffer();
    b.push(single, text);
    buf.current = b;
    setPart({ start: Number(res.headers.get("X-Log-Start") ?? 0), size: part.size });
    setFollow(false);
    const i = b.lines.findIndex((l) => l.text === m.line || l.text.startsWith(m.line));
    bump();
    window.setTimeout(() => {
      if (box.current && i >= 0) box.current.scrollTop = Math.max(0, i * LINE_H - box.current.clientHeight / 2);
    }, 80);
  };

  // only the lines in sight (and a few around) are in the page
  const height = box.current?.clientHeight || 600;
  const first = wrap ? 0 : Math.max(0, Math.floor(scrollTop / LINE_H) - 30);
  const last = wrap ? lines.length : Math.min(lines.length, first + Math.ceil(height / LINE_H) + 60);
  const prefix = rank === "all" && ranks.length > 1;
  const current = hits.length ? hits[Math.min(cursor, hits.length - 1)] : -1;

  return (
    <div className={full ? "fixed inset-0 z-50 flex flex-col bg-surface" : "flex h-full min-h-0 flex-col"}>
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-1.5 text-xs">
        <Input
          aria-label="在输出里搜索"
          placeholder="搜索"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setCursor(0);
            setFound(null);
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") go(e.shiftKey ? cursor - 1 : cursor + 1);
          }}
          className="mono !h-7 !w-44 text-xs"
        />
        {query && (
          <>
            <span className="text-muted">{hits.length ? `${Math.min(cursor, hits.length - 1) + 1} / ${hits.length} 处` : "没有找到"}</span>
            <Button onClick={() => go(cursor - 1)} disabled={!hits.length} aria-label="上一处">
              ↑
            </Button>
            <Button onClick={() => go(cursor + 1)} disabled={!hits.length} aria-label="下一处">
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
            setFollow(!follow);
            if (!follow && box.current) box.current.scrollTop = box.current.scrollHeight;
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
            {found.more ? "+" : ""} 处「{found.query}」{part ? "：点一行跳到那里" : ""}
          </div>
          {found.matches.map((m) => (
            <button key={m.at} type="button" role="listitem" onClick={() => void jump(m)} className="mono block w-full truncate text-left hover:bg-sunk">
              {m.line}
            </button>
          ))}
        </div>
      )}
      {err ? (
        <p className="p-3 text-xs text-muted">{err}</p>
      ) : (
        <div
          ref={box}
          onScroll={onScroll}
          role="log"
          aria-label="输出"
          className="mono relative min-h-24 flex-1 overflow-auto bg-paper px-3 py-2 text-[11.5px] text-ink"
          style={{ lineHeight: `${LINE_H}px` }}
        >
          {part && part.start > 0 && (
            <button type="button" onClick={() => void loadEarlier()} style={{ height: LINE_H }} className="block text-accent hover:underline">
              ── 加载更早的输出（还有 {fmtBytes(part.start)}；往上滚动也会加载）──
            </button>
          )}
          {live && !fromStart && loaded && (
            <button type="button" onClick={() => setFromStart(true)} style={{ height: LINE_H }} className="block text-faint hover:underline">
              ── 显示的是最后 {TAIL_LINES} 行起的输出：点这里从头加载 ──
            </button>
          )}
          {buf.current.dropped > 0 && <div className="text-faint" style={{ height: LINE_H }}>── 更早的 {buf.current.dropped} 行已省略（下载可看全部）──</div>}
          {wrap && all.length > WRAPPED_MAX && <div className="text-faint">── 自动换行时只显示最后 {WRAPPED_MAX} 行 ──</div>}
          {lines.length === 0 ? (
            <div className="text-faint">{!loaded ? (live ? "等待输出…" : "加载中…") : live ? "等待输出…" : "（没有输出）"}</div>
          ) : (
            <div style={wrap ? undefined : { height: lines.length * LINE_H, position: "relative" }}>
              <div style={wrap ? undefined : { position: "absolute", top: first * LINE_H, left: 0, right: 0 }}>
                {lines.slice(first, last).map((l, i) => (
                  <Row key={l.id} line={l} prefix={prefix} query={query} current={first + i === current} wrap={wrap} />
                ))}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function fmtBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${Math.round(n / (1 << 10))} KB`;
  return `${n} B`;
}
