// 集群环境变量: what every DevPod and job rank in a cluster is told of it
// by its environment — where the models are, which network card — unless
// it declines (spec.clusterEnv: none). Rows of name and value; a variable
// the DevPod or the job sets itself stands over these.
import { useState } from "react";
import { Button } from "../../design/Button";
import { Drawer } from "../../design/Drawer";
import { Input, Notice } from "../../design/Form";
import type { AdminCluster, ClusterEnvVar } from "./api";

const NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;

export function ClusterEnvDrawer({ c, onSave, onClose, error, saving }: { c: AdminCluster; onSave: (env: ClusterEnvVar[]) => void; onClose: () => void; error?: string; saving?: boolean }) {
  const [rows, setRows] = useState<{ name: string; value: string }[]>(() => (c.env ?? []).map((v) => ({ name: v.name, value: v.value ?? "" })));
  const set = (i: number, p: Partial<{ name: string; value: string }>) => setRows(rows.map((r, j) => (j === i ? { ...r, ...p } : r)));
  const kept = rows.filter((r) => r.name.trim() !== "" || r.value !== "");
  const names = kept.map((r) => r.name.trim());
  const problem = (i: number) => {
    const n = rows[i].name.trim();
    if (n === "" && rows[i].value === "") return "";
    if (!NAME.test(n)) return "名字只能是字母、数字和下划线，不以数字开头";
    if (names.filter((x) => x === n).length > 1) return "这个名字重复了";
    return "";
  };
  const bad = rows.some((_, i) => problem(i) !== "");
  // a pasted block of NAME=value lines fills the rows
  const paste = (i: number, text: string) => {
    const lines = text.split(/\r?\n/).filter((l) => l.includes("="));
    if (lines.length < 2 && !(lines.length === 1 && text.includes("\n"))) return false;
    const add = lines.map((l) => {
      const at = l.indexOf("=");
      return { name: l.slice(0, at).trim().replace(/^export\s+/, ""), value: l.slice(at + 1) };
    });
    setRows([...rows.slice(0, i), ...add, ...rows.slice(i + 1)]);
    return true;
  };
  return (
    <Drawer
      open
      onOpenChange={(o) => !o && onClose()}
      title={`${c.displayName || c.name} 的环境变量`}
      width={640}
      actions={
        <>
          <Button onClick={onClose}>取消</Button>
          <Button variant="primary" disabled={bad || saving} onClick={() => onSave(kept.map((r) => ({ name: r.name.trim(), value: r.value })))}>
            保存
          </Button>
        </>
      }
    >
      <div className="space-y-2 text-xs">
        <p className="text-muted">这个集群里的 DevPod 和任务副本启动时带上这些变量；它们自己设了同名变量的，以自己的为准。所有用户都能看到，不要放密钥。</p>
        {rows.map((r, i) => (
          <div key={i}>
            <div className="flex items-center gap-2">
              <span className="w-56">
                <Input
                  aria-label={`变量 ${i + 1} 的名字`}
                  className="mono"
                  placeholder="MODEL_DIR"
                  value={r.name}
                  onChange={(e) => set(i, { name: e.target.value })}
                  onPaste={(e) => {
                    if (paste(i, e.clipboardData.getData("text"))) e.preventDefault();
                  }}
                />
              </span>
              <span className="text-faint">=</span>
              <span className="min-w-0 flex-1">
                <Input aria-label={`变量 ${i + 1} 的值`} className="mono" placeholder="/mnt/models" value={r.value} onChange={(e) => set(i, { value: e.target.value })} />
              </span>
              <button type="button" className="text-muted hover:text-fail" aria-label={`删除变量 ${i + 1}`} onClick={() => setRows(rows.filter((_, j) => j !== i))}>
                ✕
              </button>
            </div>
            {problem(i) && <p className="pt-0.5 text-[11px] text-fail">{problem(i)}</p>}
          </div>
        ))}
        <Button onClick={() => setRows([...rows, { name: "", value: "" }])}>添加变量</Button>
        {error && <Notice>{error}</Notice>}
      </div>
    </Drawer>
  );
}
