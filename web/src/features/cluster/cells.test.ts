import { describe, expect, it } from "vitest";
import type { ClusterMachine, MachineHolder } from "../../data/api";
import { cellsOf, hasRoom, naturalCompare, ownerColour, partitionFree, partsOf, sectionsOf, shortNames } from "./cells";

const held = (owner: string, gpus: number, o: Partial<MachineHolder> = {}): MachineHolder => ({ what: "job", owner, gpus, cpus: gpus * 8, ...o });
const machine = (name: string, o: Partial<ClusterMachine> = {}): ClusterMachine => ({ name, model: "A100", gpu: 8, gpuTotal: 8, cpu: 64, cpuTotal: 64, holders: [], ...o });
const kinds = (m: ClusterMachine) => cellsOf(m).map((c) => (c.kind === "owner" ? c.owner : c.kind));

describe("cells", () => {
  it("a card each, mine first, then each other's by how many, then the free", () => {
    const m = machine("g3", { gpu: 1, holders: [held("bob", 4, { what: "devpod" }), held("me", 2, { mine: true }), held("carol", 1), held("dave", 8, { what: "reservation" })] });
    expect(kinds(m)).toEqual(["mine", "mine", "bob", "bob", "bob", "bob", "carol", "free"]);
  });

  it("cards neither free nor anyone's are busy; holders over what there is never make more cells", () => {
    expect(kinds(machine("a", { gpu: 2, holders: [held("bob", 4)] }))).toEqual(["bob", "bob", "bob", "bob", "busy", "busy", "free", "free"]);
    expect(kinds(machine("b", { gpu: 0, holders: [held("x", 6), held("y", 4, { what: "devpod" })] }))).toEqual(["x", "x", "x", "x", "x", "x", "y", "y"]);
  });

  it("16 cards, one card, or none (its cores in parts)", () => {
    expect(cellsOf(machine("a", { gpu: 16, gpuTotal: 16 }))).toHaveLength(16);
    expect(cellsOf(machine("b", { gpu: 0, gpuTotal: 1, holders: [held("bob", 1)] })).map((c) => c.owner)).toEqual(["bob"]);
    const c = machine("c", { model: undefined, gpu: 0, gpuTotal: 0, cpu: 40, cpuTotal: 64, holders: [{ what: "devpod", owner: "alice", gpus: 0, cpus: 24 }] });
    expect(cellsOf(c)).toEqual([]);
    expect(partsOf(c)).toEqual([{ kind: "owner", owner: "alice", amount: 24 }, { kind: "free", amount: 40 }]);
  });

  it("a name's colour is its own, one of ten, the same each time", () => {
    expect(ownerColour("alice")).toBe(ownerColour("alice"));
    const names = Array.from({ length: 300 }, (_, i) => `user${i}`);
    expect(names.every((n) => /^var\(--owner-\d\)$/.test(ownerColour(n)))).toBe(true);
    expect(new Set(names.map(ownerColour)).size).toBe(10);
  });

  it("machines in natural order", () => {
    expect(["g10", "g2", "g1"].sort(naturalCompare)).toEqual(["g1", "g2", "g10"]);
  });

  it("a section per cluster, a group per model (no cards last), free summed over what is kept", () => {
    const items = [{ cluster: "st", machines: [machine("g10", { gpu: 0, holders: [held("bob", 8)] }), machine("c1", { model: undefined, gpu: 0, gpuTotal: 0, cpu: 10 }), machine("g2")] }];
    const [st] = sectionsOf(items);
    expect([st.cluster, st.machines, st.gpu, st.cpu]).toEqual(["st", 3, 8, 138]);
    expect(st.groups.map((g) => [g.model, g.machines.map((m) => m.name), g.gpu])).toEqual([["A100", ["g2", "g10"], 8], ["", ["c1"], 0]]);
    const [roomy] = sectionsOf(items, hasRoom);
    expect([roomy.machines, roomy.groups.map((g) => g.machines.map((m) => m.name))]).toEqual([2, [["g2"], ["c1"]]]);
  });

  it("a partition's free is its clusters' machines'", () => {
    const items = [{ cluster: "st", machines: [machine("g1"), machine("g2", { gpu: 2 })] }, { cluster: "yc", machines: [machine("a1", { gpu: 0 })] }, { cluster: "x", machines: [machine("z")] }];
    expect(partitionFree([{ name: "gpu", clusters: ["st", "yc"] }], items)).toEqual([{ name: "gpu", gpu: 10, cpu: 192 }]);
  });

  it("a hair of cores left by rounding is not 占用", () => {
    const m = machine("c", { model: undefined, gpu: 0, gpuTotal: 0, cpu: 40, cpuTotal: 64, holders: [{ what: "job", owner: "bob", gpus: 0, cpus: 23.99999 }] });
    expect(partsOf(m).map((p) => p.kind)).toEqual(["owner", "free"]);
  });

  it("names said without what the group's all share, up to a separator", () => {
    expect(shortNames(["st-b300-n01", "st-b300-n02", "st-b300-n10"])).toEqual(["n01", "n02", "n10"]);
    expect(shortNames(["g1", "g10", "g2"])).toEqual(["g1", "g10", "g2"]);
    expect(shortNames(["node-a.lab", "node-b.lab"])).toEqual(["a.lab", "b.lab"]);
    expect(shortNames(["st-b300-n01"])).toEqual(["st-b300-n01"]);
  });
});
