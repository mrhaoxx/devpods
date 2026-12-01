import { describe, expect, it } from "vitest";
import { complete, quoteItem, type Field } from "./conditionComplete";

const words = { cluster: ["st", "st2", "a5"], partition: ["gpu", "cpu"], machine: ["st1-01", "st1-02", "gpu node"], group: ["ops"] };
const at = (text: string, fields?: Field[], everyone = false) => {
  const c = complete(text, text.length, words, fields, everyone);
  return { ...c, texts: c.options.map((o) => o.text) };
};

describe("what a condition may go on with", () => {
  it("begins with a field", () => {
    expect(at("").texts).toEqual(["cluster", "partition", "machine", "user", "group", "not"]);
    expect(at("", ["cluster", "partition", "machine"]).texts).toEqual(["cluster", "partition", "machine", "not"]);
    expect(at("", undefined, true).texts).toContain("everyone");
    const c = at("par");
    expect(c.texts).toEqual(["partition"]);
    expect([c.from, c.to, c.options[0].insert]).toEqual([0, 3, "partition "]);
  });

  it("then an operator, then the names of that field", () => {
    expect(at("partition ").texts).toEqual(["=", "!=", "in (…)", "not in (…)"]);
    expect(at("partition = ").texts).toEqual(["gpu", "cpu"]);
    expect(at("partition=").texts).toEqual(["gpu", "cpu"]);
    expect(at("cluster != s").texts).toEqual(["st", "st2"]);
    // a name with other characters goes in quoted; one found inside a name comes after those that begin with it
    const m = at("machine = 02");
    expect(m.texts).toEqual(["st1-02"]);
    expect(at("machine = gpu").options[0].insert).toBe('"gpu node" ');
    // typed in full: nothing more
    expect(at("partition = gpu").texts).toEqual([]);
  });

  it("lists: a name, then a comma or the end", () => {
    expect(at("cluster in ").texts).toEqual(["("]);
    expect(at("cluster in (").texts).toEqual(["st", "st2", "a5"]);
    expect(at("cluster in (st, a").texts).toEqual(["a5"]);
    expect(at("cluster in (st").options.map((o) => o.insert)).toEqual(["st", "st2"]); // no space: a comma may follow
    expect(at("cluster in (st ").texts).toEqual([",", ")"]);
    expect(at("cluster not ").texts).toEqual(["in (…)"]);
    expect(at("cluster not in (").texts).toEqual(["st", "st2", "a5"]);
  });

  it("after a test, a joiner; after a joiner, a field again", () => {
    expect(at("partition = gpu ").texts).toEqual(["and", "or"]);
    expect(at("cluster in (st, a5) ").texts).toEqual(["and", "or"]);
    expect(at("partition = gpu a").texts).toEqual(["and"]);
    expect(at("partition = gpu and ").texts).toContain("machine");
    expect(at("partition = gpu and not ").texts).toContain("machine");
    expect(at("(partition = gpu or cluster = a5) and m").texts).toEqual(["machine"]);
  });

  it("offers for the caret, not the end", () => {
    const text = "cluster = st and machine = x";
    const c = complete(text, 11, words); // the caret inside "st", after its s
    expect(text.slice(c.from, c.to)).toBe("st");
    expect(c.options.map((o) => o.text)).toEqual(["st", "st2"]);
  });

  it("quotes what the language would read otherwise", () => {
    expect(quoteItem("st1-01")).toBe("st1-01");
    expect(quoteItem("in")).toBe('"in"');
    expect(quoteItem('a "b"')).toBe('"a \\"b\\""');
  });
});
