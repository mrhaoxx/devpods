import { describe, expect, it } from "vitest";
import { parseJobFilter, statesOf } from "./jobFilter";

describe("parseJobFilter", () => {
  it("owner:/user:, cluster:/partition:, states by word (English or the chips' own), the rest the name or id", () => {
    expect(parseJobFilter('owner:bob cluster:st Running 失败 "my sft" k31')).toEqual({
      owner: "bob",
      where: "st",
      states: ["Starting", "Running", "Failed"],
      q: "my sft k31",
    });
    expect(parseJobFilter("user:alice partition:gpu state:timedout")).toEqual({ owner: "alice", where: "gpu", states: ["TimedOut"], q: "" });
    expect(parseJobFilter("  ")).toEqual({ states: [], q: "" });
    // a key it does not know is a word like any other
    expect(parseJobFilter("foo:bar")).toEqual({ states: [], q: "foo:bar" });
  });
});

describe("statesOf", () => {
  it("the chips' states and the typed ones together; none at all: every state", () => {
    expect(statesOf([], [])).toEqual(["Queued", "Starting", "Running", "Succeeded", "Failed", "Cancelled", "TimedOut"]);
    expect(statesOf(["failed"], [])).toEqual(["Failed"]);
    expect(statesOf(["running"], ["Failed"])).toEqual(["Starting", "Running", "Failed"]);
  });
});
