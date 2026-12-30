import { Field, Select } from "../../../design/Form";
import type { PartialType } from "./api";

export const limitHint = "同一节点的运行中 DevPod 共享额度。未填写的 CPU 和内存上限将在启动时按剩余额度自动补齐。";

export function PartialFields({
  kind,
  quantity,
  onChange,
}: {
  kind: PartialType;
  quantity: number;
  onChange: (kind: PartialType, quantity: number) => void;
}) {
  const cpu = kind === "partial-cpu";
  const min = cpu ? 4 : 1;
  const max = cpu ? 32 : 4;
  return (
    <div className="space-y-2">
      <div className="grid grid-cols-2 gap-2">
        <Field label="部分预约资源">
          <Select
            aria-label="部分预约资源"
            value={kind}
            onChange={(e) => {
              const next = e.target.value as PartialType;
              onChange(next, next === "partial-cpu" ? 4 : 1);
            }}
          >
            <option value="partial-cpu">部分 CPU</option>
            <option value="partial-gpu">部分 GPU</option>
          </Select>
        </Field>
        <Field label={cpu ? "CPU 核数" : "GPU 数量"}>
          <Select aria-label={cpu ? "CPU 核数" : "GPU 数量"} value={quantity} onChange={(e) => onChange(kind, Number(e.target.value))}>
            {Array.from({ length: max - min + 1 }, (_, i) => i + min).map((n) => (
              <option value={n} key={n}>
                {n} {cpu ? "核" : "张"}
              </option>
            ))}
          </Select>
        </Field>
      </div>
      <p className="text-xs text-muted">
        {cpu ? "每核每小时 1/512 Credit，不含 GPU" : "每张每小时 1/8 Credit，按比例分配 CPU 和内存"}。夜间及周末同价。
      </p>
    </div>
  );
}
