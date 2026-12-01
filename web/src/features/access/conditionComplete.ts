// What may come next in a condition (the access rules' language) at the
// caret: a field, an operator, a value of the field's kind, or a joiner.
// The server reads conditions; this only knows enough of their shape to
// offer the next word.

export type Field = "cluster" | "partition" | "machine" | "user" | "group";
/** the names there are to offer for each field's values */
export type Words = Partial<Record<Field, string[]>>;
export type Option = { text: string; insert: string; kind: string };
export type Completion = { from: number; to: number; options: Option[] };

export const ALL_FIELDS: Field[] = ["cluster", "partition", "machine", "user", "group"];
const FIELD_LABEL: Record<Field, string> = { cluster: "集群", partition: "分区", machine: "机器", user: "用户", group: "用户组" };
const KEYWORDS = new Set(["and", "or", "not", "in", "everyone"]);
const PLAIN = /^[A-Za-z0-9_][A-Za-z0-9_.*?-]*$/;
/** quoteItem: a name as the language takes it — quoted when it has other characters or is one of its words. */
export const quoteItem = (s: string) => (PLAIN.test(s) && !KEYWORDS.has(s) ? s : `"${s.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`);

type Tok = { t: string; at: number; end: number; word: boolean };

function lex(src: string): Tok[] {
  const out: Tok[] = [];
  const re = /\s+|!=|[(),=]|"(?:[^"\\]|\\.)*"?|[^\s(),=!"]+|!/g;
  for (let m = re.exec(src); m; m = re.exec(src)) {
    if (/^\s/.test(m[0])) continue;
    out.push({ t: m[0], at: m.index, end: m.index + m[0].length, word: !/^(?:!=|[(),=!])$/.test(m[0]) });
  }
  return out;
}

type State = { s: "start" | "field" | "in" | "notin" | "value" | "list" | "listAfter" | "after"; f?: Field };

function step(st: State, tok: Tok, fields: Field[]): State {
  const w = tok.t;
  switch (st.s) {
    case "start":
      if (w === "not" || w === "(") return { s: "start" };
      if ((fields as string[]).includes(w)) return { s: "field", f: w as Field };
      return { s: "after" };
    case "field":
      if (w === "=" || w === "!=") return { s: "value", f: st.f };
      if (w === "in") return { s: "in", f: st.f };
      if (w === "not") return { s: "notin", f: st.f };
      return { s: "after" };
    case "notin":
      return w === "in" ? { s: "in", f: st.f } : { s: "after" };
    case "in":
      return w === "(" ? { s: "list", f: st.f } : { s: "after" };
    case "value":
      return { s: "after" };
    case "list":
      return tok.word ? { s: "listAfter", f: st.f } : { s: "list", f: st.f };
    case "listAfter":
      if (w === ",") return { s: "list", f: st.f };
      return w === ")" ? { s: "after" } : { s: "listAfter", f: st.f };
    case "after":
      return w === "and" || w === "or" ? { s: "start" } : { s: "after" };
  }
}

/**
 * complete: what to offer at caret in text — the options, and the stretch
 * of text one of them replaces (the word being typed). fields: the fields
 * this condition may test; everyone: whether "everyone" is one of its words.
 */
export function complete(text: string, caret: number, words: Words, fields: Field[] = ALL_FIELDS, everyone = false): Completion {
  const toks = lex(text.slice(0, caret));
  // the word being typed: one that ends at the caret
  let partial = "";
  let from = caret;
  const last = toks[toks.length - 1];
  if (last && last.word && last.end === caret) {
    partial = last.t;
    from = last.at;
    toks.pop();
  }
  let st: State = { s: "start" };
  for (const t of toks) st = step(st, t, fields);
  const p = partial.replace(/^"/, "").toLowerCase();
  const starts = (s: string) => s.toLowerCase().startsWith(p);
  let options: Option[] = [];
  switch (st.s) {
    case "start":
      options = [
        ...fields.map((f) => ({ text: f, insert: `${f} `, kind: FIELD_LABEL[f] })),
        { text: "not", insert: "not ", kind: "取反" },
        ...(everyone ? [{ text: "everyone", insert: "everyone ", kind: "所有人" }] : []),
      ].filter((o) => starts(o.text));
      break;
    case "field":
      options = [
        { text: "=", insert: "= ", kind: "是" },
        { text: "!=", insert: "!= ", kind: "不是" },
        { text: "in (…)", insert: "in (", kind: "是其中之一" },
        { text: "not in (…)", insert: "not in (", kind: "都不是" },
      ].filter((o) => starts(o.text));
      break;
    case "notin":
      options = [{ text: "in (…)", insert: "in (", kind: "都不是" }].filter((o) => starts(o.text));
      break;
    case "in":
      options = partial ? [] : [{ text: "(", insert: "(", kind: "列出名字" }];
      break;
    case "value":
    case "list": {
      const all = words[st.f!] ?? [];
      const hit = [...all.filter(starts), ...all.filter((s) => !starts(s) && s.toLowerCase().includes(p))];
      options = hit.slice(0, 50).map((s) => ({ text: s, insert: quoteItem(s) + (st.s === "value" ? " " : ""), kind: FIELD_LABEL[st.f!] }));
      // typed in full already: nothing more to offer for it
      if (options.length === 1 && quoteItem(options[0].text) === partial) options = [];
      break;
    }
    case "listAfter":
      options = partial
        ? []
        : [
            { text: ",", insert: ", ", kind: "再加一个" },
            { text: ")", insert: ") ", kind: "列完了" },
          ];
      break;
    case "after":
      options = [
        { text: "and", insert: "and ", kind: "并且" },
        { text: "or", insert: "or ", kind: "或者" },
      ].filter((o) => (partial ? starts(o.text) : toks.length > 0));
      break;
  }
  // the whole word the caret is in is replaced, its rest after the caret too
  const rest = /^[^\s(),=!"]*/.exec(text.slice(caret))?.[0].length ?? 0;
  return { from, to: caret + (partial ? rest : 0), options };
}
