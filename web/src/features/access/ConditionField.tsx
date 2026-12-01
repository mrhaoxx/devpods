// A condition (the access rules' and grants' language) as it is typed,
// with how to write one and what it names, previewed once typing pauses —
// the server reads it: the page has no parser of its own.
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Field } from "../../design/Form";
import { useClusterList } from "../../data/clusterFilter";
import { useDebounced } from "../../lib/useDebounced";
import { previewMatch, type Group, type Preview } from "./api";
import { ConditionInput, useMachineWords } from "./ConditionInput";
import { ALL_FIELDS, type Field as CondField } from "./conditionComplete";

export type Condition = {
  text: string;
  setText: (v: string) => void;
  err?: { offset: number; message: string };
  hits: Exclude<Preview, { error: { offset: number; message: string } }> | null;
  /** the condition as typed is wrong */
  bad: boolean;
};

/** useCondition: a condition being typed (enabled: previewed at all). */
export function useCondition(initial: string, enabled = true): Condition {
  const [match, setMatch] = useState(initial);
  const [text, setText] = useDebounced(match, setMatch, 300);
  const preview = useQuery({ queryKey: ["access-preview", match], queryFn: () => previewMatch(match), enabled });
  const err = preview.data?.error;
  const hits = preview.data && !preview.data.error ? preview.data : null;
  return { text, setText, err, hits, bad: enabled && !!err && text === match };
}

export function ConditionField({ c, groups, hint, warnUnreservable, fields }: { c: Condition; groups: Group[]; hint?: string; warnUnreservable?: boolean; fields?: CondField[] }) {
  const clusters = useClusterList().data?.items ?? [];
  const machineWords = useMachineWords();
  const { err, hits } = c;
  const machines = (hits?.machines ?? []).reduce((a, m) => ({ count: a.count + m.count, maybe: a.maybe + m.maybe, unreservable: a.unreservable + m.unreservable }), { count: 0, maybe: 0, unreservable: 0 });
  return (
    <>
      <Field label="条件" hint={hint}>
        <ConditionInput value={c.text} onChange={c.setText} words={{ ...machineWords, cluster: clusters.map((x) => x.name), group: groups.map((g) => g.name) }} everyone rows={3} fields={fields} />
      </Field>
      <p className="text-[11px] text-muted">
        边写边补全：字段 {(fields ?? ALL_FIELDS).map((f) => <code key={f}>{f} </code>)}，运算 <code>=</code> <code>!=</code> <code>in (…)</code>{" "}
        <code>not in (…)</code>，用 <code>and</code> <code>or</code> <code>not</code> 和括号组合；名字可用 <code>*</code> 通配，机器可写标签 <code>key=value</code>。
      </p>
      {err && (
        <p className="text-fail">
          第 {err.offset + 1} 个字符：{err.message}
        </p>
      )}
      {hits && (
        <p className="text-muted">
          命中集群 {hits.clusters.length ? hits.clusters.map((x) => (x.maybe ? `${x.name}（可能）` : x.name)).join("、") : "无"}；{machines.count} 台机器
          {machines.maybe > 0 && `（${machines.maybe} 台可能命中，取决于其他条件）`}；{hits.users.count} / {hits.users.total} 个用户
          {hits.users.maybe > 0 && `（${hits.users.maybe} 个可能命中，取决于集群和机器）`}，以后的新用户也按条件判断
          {warnUnreservable && machines.unreservable > 0 && <span className="text-warm">；其中 {machines.unreservable} 台没标可预约，需预约的人将用不了它们</span>}
        </p>
      )}
      {hits && hits.machines.length > 1 && (
        <p className="text-[11px] text-muted">
          各集群：
          {hits.machines.map((m, i) => (
            <span key={m.cluster ?? i} title={m.names.join(" ")}>
              {i > 0 && "、"}
              {`${m.cluster ?? ""} ${m.count} 台${m.maybe > 0 ? `（${m.maybe} 台可能）` : ""}`}
            </span>
          ))}
        </p>
      )}
    </>
  );
}
