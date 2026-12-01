// A token's own rules as the page edits them: a condition (the access
// rules' language, written with completion; the server reads it) and what
// is allowed where it holds.
import type { TokenRule } from "../../data/api";

/** match: the condition, as written ("" = every machine) */
export type Draft = {
  match: string;
  use: "use" | "view";
  home: boolean;
  privileged: boolean;
  hostPID: boolean;
  hostIPC: boolean;
  hostNetwork: boolean;
  caps: string;
  hostPaths: { path: string; writable: boolean }[];
};

export const emptyDraft = (): Draft => ({ match: "", use: "use", home: true, privileged: false, hostPID: false, hostIPC: false, hostNetwork: false, caps: "", hostPaths: [] });

const splitList = (s: string) => s.split(/[\s,，]+/).filter(Boolean);

/** ruleOf: the rule a draft is. */
export function ruleOf(d: Draft): TokenRule {
  const match = d.match.trim();
  if (d.use === "view") return { match, effect: { allow: true, readOnly: true } };
  const privileges: NonNullable<TokenRule["effect"]["privileges"]> = {};
  if (d.privileged) privileges.privileged = true;
  if (d.hostPID) privileges.hostPID = true;
  if (d.hostIPC) privileges.hostIPC = true;
  if (d.hostNetwork) privileges.hostNetwork = true;
  const caps = splitList(d.caps);
  if (caps.length && !d.privileged) privileges.capabilities = caps;
  const paths = d.hostPaths.filter((h) => h.path.trim() !== "").map((h) => ({ path: h.path.trim(), ...(h.writable ? { writable: true } : {}) }));
  return {
    match,
    effect: {
      allow: true,
      ...(Object.keys(privileges).length ? { privileges } : {}),
      ...(paths.length ? { hostPaths: paths } : {}),
      ...(d.home ? {} : { noHome: true }),
    },
  };
}

/** draftOf: a kept rule, for editing. */
export function draftOf(r: TokenRule): Draft {
  const p = r.effect.privileges ?? {};
  return {
    match: r.match,
    use: r.effect.readOnly ? "view" : "use",
    home: !r.effect.noHome,
    privileged: !!p.privileged,
    hostPID: !!p.hostPID,
    hostIPC: !!p.hostIPC,
    hostNetwork: !!p.hostNetwork,
    caps: (p.capabilities ?? []).join(" "),
    hostPaths: (r.effect.hostPaths ?? []).map((h) => ({ path: h.path, writable: !!h.writable })),
  };
}

/** allowedText: what a rule allows there, in words. */
export function allowedText(e: TokenRule["effect"]): string {
  if (e.readOnly) return "只看";
  const p = e.privileges ?? {};
  const extra = [
    p.privileged ? "特权容器" : "",
    p.hostNetwork ? "主机网络" : "",
    p.hostPID ? "主机 PID" : "",
    p.hostIPC ? "主机 IPC" : "",
    p.capabilities?.length ? `cap ${p.capabilities.join(" ")}` : "",
    e.hostPaths?.length ? `主机路径 ${e.hostPaths.map((h) => h.path + (h.writable ? "（可写）" : "")).join("、")}` : "",
  ].filter(Boolean);
  return ["可使用", extra.length ? extra.join("、") : "普通容器", e.noHome ? "不挂家目录" : ""].filter(Boolean).join(" · ");
}
