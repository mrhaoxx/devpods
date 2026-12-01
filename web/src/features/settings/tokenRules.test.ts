import { describe, expect, it } from "vitest";
import { allowedText, draftOf, emptyDraft, ruleOf } from "./tokenRules";

describe("a token's rules as the page edits them", () => {
  it("makes the rule a draft is, and the draft a rule is", () => {
    const d = { ...emptyDraft(), match: " machine = n2 ", home: false, hostNetwork: true, caps: "NET_ADMIN, SYS_PTRACE", hostPaths: [{ path: " /data ", writable: true }, { path: "", writable: false }] };
    const r = ruleOf(d);
    expect(r).toEqual({ match: "machine = n2", effect: { allow: true, privileges: { hostNetwork: true, capabilities: ["NET_ADMIN", "SYS_PTRACE"] }, hostPaths: [{ path: "/data", writable: true }], noHome: true } });
    expect(ruleOf(draftOf(r))).toEqual(r);
    // to see only: nothing else beside it
    expect(ruleOf({ ...d, use: "view" })).toEqual({ match: "machine = n2", effect: { allow: true, readOnly: true } });
    // a privileged container has every capability: none are listed
    expect(ruleOf({ ...emptyDraft(), privileged: true, caps: "NET_ADMIN" }).effect.privileges).toEqual({ privileged: true });
    expect(ruleOf(emptyDraft())).toEqual({ match: "", effect: { allow: true } });
  });

  it("says what a rule allows in words", () => {
    expect(allowedText({ allow: true })).toBe("可使用 · 普通容器");
    expect(allowedText({ allow: true, readOnly: true })).toBe("只看");
    expect(allowedText({ allow: true, noHome: true, privileges: { hostNetwork: true }, hostPaths: [{ path: "/data", writable: true }] })).toBe("可使用 · 主机网络、主机路径 /data（可写） · 不挂家目录");
  });
});
