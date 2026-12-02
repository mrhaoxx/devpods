import { describe, expect, it } from "vitest";
import type { Job } from "../../data/api";
import { commandLines, commandText, fmtHours, fmtRan, lifeOf, sizeText, stateParts, stateText } from "./jobs";

const now = Date.parse("2026-11-27T04:00:00Z"); // 12:00:00 in Shanghai
const job = (o: Partial<Job>): Job =>
  ({ id: "abc12", owner: "alice", phase: "Queued", nodes: 2, gpus: 8, cpus: 96, timeLimitSeconds: 86400, priority: 0, mine: true, canManage: true, submitted: "2026-11-27T03:00:00Z", ...o }) as Job;

describe("jobs", () => {
  it("a job's time counts from its start being made: starting counts too", () => {
    expect(stateText(job({ phase: "Running", attemptAt: "2026-11-27T01:00:00Z", startedAt: "2026-11-27T02:00:00Z", timeLimitSeconds: 43200 }), now)).toBe("● 运行中 · 已 3:00:00，最多再 9:00:00");
    expect(stateText(job({ phase: "Starting", attemptAt: "2026-11-27T03:00:00Z", timeLimitSeconds: 43200 }), now)).toBe("● 启动中 · 已 1:00:00，最多再 11:00:00");
  });
  it("says a job of roles by its roles, not by its largest ask times all its ranks", () => {
    const roles = [{ name: "prefill", replicas: 1, gpus: 8, cpus: 127 }, { name: "decode", replicas: 2, gpus: 8, cpus: 127 }, { name: "router", replicas: 1, cpus: 8 }];
    const j = { nodes: 0, tasks: 4, gpus: 8, cpus: 127, roles };
    expect(sizeText(job(j))).toBe("prefill 8 卡 + decode 2×8 卡 + router 8 核");
    expect(stateText(job({ ...j, reason: "capacity", detail: { need: "24", needCPU: "389", free: "0", fit: "1" } }), now)).toBe(
      "○ 等待 · 空闲卡不够（prefill 8 卡 + decode 2×8 卡 + router 8 核，4 个里只放得下 1 个，共空 0 卡）",
    );
  });
  it("says a job's state in words", () => {
    expect(stateText(job({ phase: "Running", startedAt: "2026-11-27T01:00:00Z", timeLimitSeconds: 43200 }), now)).toBe("● 运行中 · 已 3:00:00，最多再 9:00:00");
    expect(stateText(job({ phase: "Starting" }), now)).toBe("● 启动中");
    expect(stateText(job({ reason: "capacity", detail: { need: "32", free: "18" }, expectedStart: "2026-11-27T18:10:00Z" }), now)).toBe("○ 等待 · 空闲卡不够（要 32，剩 18）· 预计 明天 02:10:00 前后");
    expect(stateText(job({ reason: "capacity", detail: { need: "4", free: "0" }, expectedStart: "2026-11-27T06:00:00Z" }), now)).toBe("○ 等待 · 空闲卡不够（要 4，剩 0）· 预计 今天 14:00:00 前后");
    // how many machines have room for a rank: free cards spread thin are said
    expect(stateText(job({ nodes: 4, gpus: 8, reason: "capacity", detail: { need: "32", free: "18", fit: "1" } }), now)).toBe("○ 等待 · 空闲卡不够（4 台 · 每台 8 卡，只有 1 台放得下，共空 18 卡）");
    expect(stateText(job({ nodes: 2, gpus: 0, cpus: 64, reason: "capacity", detail: { needCPU: "128", freeCPU: "100", fit: "0" } }), now)).toBe("○ 等待 · 空闲核不够（2 台 · 每台 64 核，只有 0 台放得下，共空 100 核）");
    expect(stateText(job({ gpus: 0, reason: "capacity", detail: { needCPU: "64", freeCPU: "16" } }), now)).toBe("○ 等待 · 空闲核不够（要 64，剩 16）");
    expect(stateText(job({ reason: "behind", detail: { head: "xyz34" } }), now)).toBe("○ 等待 · 排在 xyz34 后");
    expect(stateText(job({ reason: "quota" }), now)).toBe("○ 等待 · 超出配额");
    expect(stateText(job({ reason: "rules", detail: { scheduler: "0/2 nodes are available: 2 Insufficient memory" } }), now)).toBe(
      "○ 等待 · 调度规则不满足（0/2 nodes are available: 2 Insufficient memory）",
    );
    expect(stateText(job({ reason: "preempting" }), now)).toBe("○ 等待 · 正在让出资源");
    expect(stateText(job({ reason: "preempted" }), now)).toBe("○ 等待 · 被抢占，重新排队");
    expect(stateText(job({ reason: "reserved" }), now)).toBe("○ 等待 · 刚有预约占了位置，重新排队");
    expect(stateText(job({ phase: "Succeeded" }), now)).toBe("已完成");
    expect(stateText(job({ phase: "Failed", detail: { exit: "3" } }), now)).toBe("失败（退出码 3）");
    expect(stateText(job({ phase: "Failed", reason: "rank-stopped" }), now)).toBe("失败（有一台被停止）");
    // a gang is its ranks on their machines: what failed is that, said as such; an image that cannot be pulled says so
    expect(stateText(job({ phase: "Failed", reason: "gang-timeout", detail: { why: "0/3 nodes are available" } }), now)).toBe("失败（几次都没能全部分到机器：0/3 nodes are available）");
    expect(stateText(job({ phase: "Failed", reason: "image-pull", detail: { rank: "0", why: "ImagePullBackOff: not found" } }), now)).toBe("失败（镜像拉不下来：ImagePullBackOff: not found）");
    expect(stateText(job({ phase: "TimedOut" }), now)).toBe("超时");
    expect(stateText(job({ phase: "Cancelled" }), now)).toBe("已取消");
  });
  it("a held job says it is held, not where it waits", () => {
    expect(stateText(job({ phase: "Queued", reason: "held", held: true }), now)).toBe("⏸ 已暂停 · 恢复后回到原来的位置");
  });

  it("says sizes and spans", () => {
    expect(sizeText(job({}))).toBe("2 台 · 每台 8 卡");
    expect(sizeText(job({ gpus: 0, cpus: 16 }))).toBe("2 台 · 每台 16 核");
    expect(fmtHours(3 * 3600e3)).toBe("3h");
    expect(fmtHours(90 * 60e3)).toBe("1h30m");
    expect(fmtHours(40 * 60e3)).toBe("40m");
    // exactly, to the second
    expect(fmtHours(19_324_000)).toBe("5h22m4s");
    expect(fmtHours(30_000)).toBe("30s");
    expect(fmtHours(0)).toBe("0s");
    // one that runs is said as a clock, its shape steady from second to second
    expect(fmtRan(19_324_000)).toBe("5:22:04");
    expect(fmtRan(19_320_000)).toBe("5:22:00"); // not "5h22m": nothing beside it jumps
    expect(fmtRan(42_000)).toBe("0:42");
    expect(fmtRan(-1)).toBe("0:00");
  });
  it("sizes a job by its ranks: on each machine, packed, and its GPU model", () => {
    expect(sizeText({ nodes: 2, gpus: 8, cpus: 96 })).toBe("2 台 · 每台 8 卡");
    expect(sizeText({ nodes: 1, gpus: 4, cpus: 48 })).toBe("4 卡"); // one machine: just what it takes
    expect(sizeText({ nodes: 1, gpus: 0, cpus: 16 })).toBe("16 核");
    expect(sizeText({ nodes: 1, tasks: 2, tasksPerNode: 2, gpus: 1, cpus: 12, gpuModel: "4090" })).toBe("1 台 · 每台 2 个任务 · 每个 1 卡 · 4090");
    expect(sizeText({ nodes: 0, tasks: 6, gpus: 1, cpus: 12 })).toBe("6 个任务 · 每个 1 卡");
    expect(sizeText({ nodes: 2, tasks: 2, gpus: 4, cpus: 48, gpuModel: "a100" })).toBe("2 台 · 每台 4 卡 · a100");
    const now = Date.parse("2026-11-27T04:00:00Z");
    expect(stateText(job({ nodes: 0, tasks: 6, gpus: 1, reason: "capacity", detail: { need: "6", free: "4", fit: "4" } }), now)).toBe("○ 等待 · 空闲卡不够（6 个任务 · 每个 1 卡，只放得下 4 个任务，共空 4 卡）");
  });

  it("a job's life: waited, started, ran, what is left to its limit", () => {
    const l = lifeOf(job({ phase: "Running", submitted: "2026-11-27T02:41:00Z", attemptAt: "2026-11-27T02:43:00Z", startedAt: "2026-11-27T02:44:00Z", timeLimitSeconds: 10800 }), Date.parse("2026-11-27T04:04:00Z"))!;
    expect(l.segments.map((s) => [s.kind, (s.to - s.from) / 60_000])).toEqual([["wait", 2], ["start", 1], ["run", 80], ["left", 99]]);
    expect([l.from, l.to, l.now, l.limitAt]).toEqual([Date.parse("2026-11-27T02:41:00Z"), Date.parse("2026-11-27T05:43:00Z"), Date.parse("2026-11-27T04:04:00Z"), Date.parse("2026-11-27T05:43:00Z")]);
  });
  it("a job cancelled while it waited: one wait, its end said", () => {
    const l = lifeOf(job({ phase: "Cancelled", submitted: "2026-11-27T02:41:00Z", finishedAt: "2026-11-27T02:43:00Z" }), now)!;
    expect(l.segments.map((s) => s.kind)).toEqual(["wait"]);
    expect(l.end).toEqual({ at: Date.parse("2026-11-27T02:43:00Z"), word: "取消" });
    expect(l.now).toBeUndefined();
  });
  it("a failed run is said failed; a queued job has no life drawn", () => {
    const l = lifeOf(job({ phase: "Failed", submitted: "2026-11-27T01:00:00Z", attemptAt: "2026-11-27T01:10:00Z", startedAt: "2026-11-27T01:15:00Z", finishedAt: "2026-11-27T02:00:00Z" }), now)!;
    expect(l.segments.at(-1)).toMatchObject({ kind: "run", failed: true });
    expect(l.end?.word).toBe("失败");
    expect(lifeOf(job({ phase: "Queued" }), now)).toBeNull();
  });
  it("started again after an earlier start (attempt after started), or a console of before (no attempt): never backwards", () => {
    const again = lifeOf(job({ phase: "Running", submitted: "2026-11-27T01:00:00Z", startedAt: "2026-11-27T01:30:00Z", attemptAt: "2026-11-27T03:00:00Z" }), now)!;
    expect(again.segments.every((s) => s.to > s.from)).toBe(true);
    const before = lifeOf(job({ phase: "Running", submitted: "2026-11-27T01:00:00Z", startedAt: "2026-11-27T02:00:00Z", timeLimitSeconds: 3600 * 3 }), now)!;
    expect(before.limitAt).toBe(Date.parse("2026-11-27T05:00:00Z"));
  });
  it("past its limit's end: nothing left drawn, the bar ends now", () => {
    const l = lifeOf(job({ phase: "Running", submitted: "2026-11-27T00:00:00Z", attemptAt: "2026-11-27T01:00:00Z", startedAt: "2026-11-27T01:00:00Z", timeLimitSeconds: 3600 }), now)!;
    expect(l.segments.some((s) => s.kind === "left")).toBe(false);
    expect(l.to).toBe(now);
  });
  it("a command split for display: one line per --flag, quoted parts and given lines whole", () => {
    expect(commandLines("python -m sglang.launch_server --model-path /m --tp 8 --ep 8 --trust-remote-code")).toEqual(["python -m sglang.launch_server", "--model-path /m", "--tp 8", "--ep 8", "--trust-remote-code"]);
    expect(commandLines(`sh -c 'torchrun --nproc 8 t.py' --x "a --b"`)).toEqual([`sh -c 'torchrun --nproc 8 t.py'`, `--x "a --b"`]);
    expect(commandLines("cd /w\npython t.py --lr 1e-4\n")).toEqual(["cd /w", "python t.py --lr 1e-4"]);
    expect(commandLines("torchrun t.py")).toEqual(["torchrun t.py"]);
  });

  it("a command shown whole: lines written as written, one line split by its flags", () => {
    expect(commandText("set -e\ncd /w\npython t.py\n")).toBe("set -e\ncd /w\npython t.py");
    expect(commandText("torchrun \\\n  --nproc 8 t.py")).toBe("torchrun \\\n  --nproc 8 t.py");
    expect(commandText("python a.py --x 1\n")).toBe("python a.py \\\n  --x 1");
  });

  it("a job's state as a badge and the words after it", () => {
    expect(stateParts(job({ phase: "Running", attemptAt: "2026-11-27T01:00:00Z", timeLimitSeconds: 43200 }), now)).toEqual({ word: "运行中", tone: "run", detail: "已 3:00:00，最多再 9:00:00" });
    expect(stateParts(job({ phase: "Starting" }), now)).toEqual({ word: "启动中", tone: "warm", detail: "" });
    expect(stateParts(job({ phase: "Failed", detail: { exit: "3" } }), now)).toEqual({ word: "失败", tone: "fail", detail: "退出码 3" });
    expect(stateParts(job({ phase: "Cancelled" }), now)).toEqual({ word: "已取消", tone: "idle", detail: "" });
    expect(stateParts(job({ held: true, reason: "held" }), now)).toEqual({ word: "已暂停", tone: "idle", detail: "恢复后回到原来的位置" });
    expect(stateParts(job({ reason: "capacity", position: 2, expectedStart: "2026-11-27T06:00:00Z" }), now, true)).toEqual({ word: "等待", tone: "accent", detail: "排第 2 · 预计 今天 14:00:00" });
  });

  it("another's job waiting for room: no free count (it is its owner's), no made-up one", () => {
    expect(stateText(job({ reason: "capacity", detail: { need: "16" } }), now)).toBe("○ 等待 · 空闲卡不够");
    expect(stateText(job({ gpus: 0, reason: "capacity", detail: { needCPU: "64" } }), now)).toBe("○ 等待 · 空闲核不够");
  });
});
