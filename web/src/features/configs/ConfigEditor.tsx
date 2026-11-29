// One config (config center spec §6.2, config-centric create spec §5.4):
// a new one, my own to edit, or someone else's to read. The variables of
// the YAML are listed as it is typed — the same reading as the server's —
// each with a type and a description. A save is checked first.
import { Badge } from "../../design/Badge";
import { devpodHref, keyOf } from "../../data/cluster";
import { refOf } from "../../data/api";
import { launchCluster } from "../../data/cluster";
import { useClusterList } from "../../data/clusterFilter";
import {
  useCallback,
  useEffect,
  useMemo,
  useState,
  type FormEvent,
} from "react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiFailure } from "../../data/api";
import { useDevPods, useMe } from "../../data/queries";
import { StatusDot } from "../../design/StatusDot";
import { provenance } from "../devpods/provenance";
import { Button } from "../../design/Button";
import { EmptyState } from "../../design/EmptyState";
import { Field, Group, Input, Notice } from "../../design/Form";
import { YamlEditor } from "../../design/yaml/YamlEditor";
import {
  checkConfig,
  createConfig,
  getConfig,
  groupLabel,
  listShareGroups,
  patchConfig,
  type CheckProblem,
  type Config,
  type ConfigPatch,
  type VarDecl,
} from "./api";
import { cleanDecl, keptDecls, VariablesTable } from "./VariablesTable";

/** What a page hands over to start a new config from. */
export type NewConfigState = {
  content?: string;
  title?: string;
  description?: string;
};

const MAX_NAME = 63;
const MAX_CONTENT = 256 << 10;
const idRE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const users = (s: string) => [...new Set(s.split(/[\s,，]+/).filter(Boolean))];

/** declsOf: what a loaded config says of its variables, as it is saved. */
const declsOf = (c?: Config): VarDecl[] =>
  (c?.variables ?? [])
    .filter((v) => !v.builtin)
    .map((v) =>
      cleanDecl({
        name: v.name,
        type: v.type,
        description: v.description,
        options: v.options,
      }),
    )
    .filter((d): d is VarDecl => d !== null);

/** MadeFrom: the DevPods launched from this config that I may see. */
function MadeFrom({ name }: { name: string }) {
  const me = useMe().data;
  const list = useDevPods(me?.admin ? "all" : "mine");
  const made = (list.data?.items ?? []).filter(
    (dp) => provenance(dp).config === name,
  );
  return (
    <section
      aria-label="由它建出的 DevPod"
      className="rounded-md border border-line p-2 text-xs"
    >
      <details open={made.length > 0 && made.length <= 10}>
        <summary className="cursor-pointer font-medium">
          由它建出的 DevPod{" "}
          <span className="mono font-normal text-faint">{made.length}</span>
        </summary>
        {made.length === 0 ? (
          <p className="text-faint">{list.isLoading ? "加载中…" : "还没有"}</p>
        ) : (
          <ul className="space-y-0.5">
            {made.map((dp) => (
              <li key={keyOf(refOf(dp))} className="flex items-center gap-1.5">
                <StatusDot phase={dp.status?.phase} showLabel={false} />
                <Link
                  to={devpodHref(refOf(dp))}
                  className="mono hover:text-accent"
                >
                  {dp.metadata.name}
                </Link>
                {dp.cluster && <span className="text-faint">{dp.cluster}</span>}
                {me?.admin && dp.spec.owner !== me.user && (
                  <span className="text-faint">{dp.spec.owner}</span>
                )}
              </li>
            ))}
          </ul>
        )}
      </details>
    </section>
  );
}

export function ConfigEditor() {
  const { name } = useParams();
  const creating = !name;
  const me = useMe().data;
  const nav = useNavigate();
  const qc = useQueryClient();
  const clusters = useClusterList().data?.items ?? [];
  const handed = (useLocation().state ?? {}) as NewConfigState;
  const q = useQuery({
    queryKey: ["config", name],
    queryFn: () => getConfig(name!),
    enabled: !creating,
    retry: false,
  });
  const loaded = q.data;

  const [id, setId] = useState("");
  const [title, setTitle] = useState(creating ? (handed.title ?? "") : "");
  const [description, setDescription] = useState(
    creating ? (handed.description ?? "") : "",
  );
  const [content, setContent] = useState(
    creating ? (handed.content ?? "") : "",
  );
  const [share, setShare] = useState("");
  const [groupShares, setGroupShares] = useState<string[]>([]);
  const shareGroups = useQuery({ queryKey: ["share-groups"], queryFn: listShareGroups }).data?.items ?? [];
  const [pub, setPub] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [decls, setDecls] = useState<VarDecl[]>([]);
  const [problems, setProblems] = useState<CheckProblem[] | null>(null);
  const onDecls = useCallback((d: VarDecl[]) => setDecls(d), []);

  useEffect(() => {
    if (!loaded) return;
    setTitle(loaded.title);
    setDescription(loaded.description);
    setContent(loaded.content);
    setShare(loaded.sharedWith.join(", "));
    setGroupShares(loaded.sharedWithGroups ?? []);
    setPub(loaded.public);
    setDecls(declsOf(loaded));
  }, [loaded]);
  const savedDecls = useMemo(() => declsOf(loaded), [loaded]);

  if (!creating && q.isError) {
    const gone = q.error instanceof ApiFailure && q.error.status === 404;
    return (
      <div className="p-4">
        <EmptyState
          tone={gone ? "neutral" : "error"}
          title={gone ? "没有这个配置，或它没有分享给你" : "加载失败"}
          hint={
            <Link to="/configs" className="text-accent hover:underline">
              ← 返回配置
            </Link>
          }
        />
      </div>
    );
  }
  if (!creating && !loaded) return <EmptyState title="加载中…" />;

  const mine = creating || !!loaded?.mine;
  const prefix = `${me?.user ?? ""}-`;
  const shownId = creating
    ? id
    : loaded!.name.startsWith(loaded!.owner + "-")
      ? loaded!.name.slice(loaded!.owner.length + 1)
      : loaded!.name;
  const idError =
    creating && id !== "" && (!idRE.test(id) || (prefix + id).length > MAX_NAME)
      ? `小写字母、数字和连字符；连同前缀不超过 ${MAX_NAME} 个字符`
      : undefined;
  const tooBig = new TextEncoder().encode(content).length > MAX_CONTENT;
  const list = users(share);
  const ok =
    !busy &&
    title.trim() !== "" &&
    content !== "" &&
    !tooBig &&
    (!creating || (id !== "" && !idError));

  const save = async (checked: boolean) => {
    setBusy(true);
    setError(null);
    setSaved(false);
    setProblems(null);
    try {
      if (!checked) {
        // what the check finds is said first; a check that cannot run stops nothing
        const found = await checkConfig(launchCluster(clusters), {
          content,
          variables: keptDecls(content, decls),
        }).then(
          (r) => r.problems,
          () => [],
        );
        if (found.length > 0) {
          setProblems(found);
          return;
        }
      }
      if (creating) {
        await createConfig({
          id,
          title: title.trim(),
          description,
          content,
          sharedWith: list,
          ...(groupShares.length ? { sharedWithGroups: [...groupShares].sort() } : {}),
          public: pub,
          ...(keptDecls(content, decls).length
            ? { variables: keptDecls(content, decls) }
            : {}),
        });
        void qc.invalidateQueries({ queryKey: ["configs"] });
        nav("/configs");
      } else {
        const was = loaded as Config;
        const body: ConfigPatch = {};
        if (title.trim() !== was.title) body.title = title.trim();
        if (description !== was.description) body.description = description;
        if (content !== was.content) body.content = content;
        if (list.join(",") !== was.sharedWith.join(",")) body.sharedWith = list;
        const groupsNow = [...groupShares].sort();
        if (groupsNow.join(",") !== [...(was.sharedWithGroups ?? [])].sort().join(",")) body.sharedWithGroups = groupsNow;
        if (pub !== was.public) body.public = pub;
        const kept = keptDecls(content, decls);
        if (JSON.stringify(kept) !== JSON.stringify(savedDecls))
          body.variables = kept;
        const next = await patchConfig(was.name, body);
        qc.setQueryData(["config", name], next);
        void qc.invalidateQueries({ queryKey: ["configs"] });
        setSaved(true);
      }
    } catch (err) {
      setError(
        err instanceof ApiFailure
          ? err.code === "CONFIG_EXISTS"
            ? `你已经有一个标识为 ${id} 的配置`
            : err.body.message
          : String(err),
      );
    } finally {
      setBusy(false);
    }
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    void save(false);
  };

  return (
    <form onSubmit={submit} className="space-y-3 p-3">
      <header className="flex flex-wrap items-center gap-2">
        <Link to="/configs" className="text-xs text-muted hover:text-accent">
          ← 配置
        </Link>
        <h1 className="text-sm font-semibold">
          {creating ? "新建配置" : loaded!.title}
        </h1>
        {!creating && loaded!.official && <Badge tone="accent">官方</Badge>}
        {!creating && loaded!.public && !loaded!.official && (
          <Badge tone="accent">公开</Badge>
        )}
        {!creating && (
          <span className="mono text-xs text-muted">
            {loaded!.name} · {loaded!.owner}
          </span>
        )}
        <span className="flex-1" />
        {!creating && loaded && (
          <Link
            to={`/?new=1&config=${encodeURIComponent(loaded.name)}`}
            className="inline-flex h-7 items-center rounded-md border border-line px-2.5 text-xs hover:bg-sunk"
          >
            用此配置创建
          </Link>
        )}
        {!creating && (
          <Button
            onClick={() =>
              nav("/configs/new", {
                state: { content, title, description } satisfies NewConfigState,
              })
            }
          >
            另存为副本
          </Button>
        )}
        {mine && (
          <Button type="submit" variant="primary" disabled={!ok}>
            保存
          </Button>
        )}
      </header>
      {!mine && (
        <Notice tone="idle">
          这是 {loaded!.owner} 的配置，你可以用它创建 DevPod
          或另存为自己的副本，不能修改原件。创建时按你自己的权限和配额检查。
        </Notice>
      )}
      {error && <Notice>{error}</Notice>}
      {saved && <Notice tone="run">已保存。</Notice>}
      {problems && (
        <section
          aria-label="保存前检查"
          className="space-y-2 rounded-md bg-warm-soft px-3 py-2 text-xs text-warm"
        >
          <div className="font-medium">
            保存前检查发现 {problems.length}{" "}
            处问题（用示例值代入变量后检查；配额和节点是否空闲在创建时才检查）：
          </div>
          <ul className="space-y-0.5">
            {problems.map((p, i) => (
              <li key={i} className="mono">
                {p.role ? `角色 ${p.role}：` : ""}
                {p.line ? `第 ${p.line} 行：` : ""}
                {p.message}
              </li>
            ))}
          </ul>
          <div className="flex gap-2">
            <Button onClick={() => setProblems(null)}>返回修改</Button>
            <Button onClick={() => void save(true)}>仍然保存</Button>
          </div>
        </section>
      )}
      {loaded?.roles?.length ? (
        <section aria-label="角色" className="rounded-md border border-line px-3 py-2 text-xs">
          <div className="mb-1 font-medium">
            角色 <span className="font-normal text-muted">（保存的内容有 {loaded.roles.length} 个文档：每个是一个角色，启动时填一个前缀，建成 &lt;你&gt;-&lt;前缀&gt;-&lt;角色&gt;）</span>
          </div>
          <table className="mono">
            <tbody>
              {loaded.roles.map((r) => (
                <tr key={r.name}>
                  <td className="pr-4">{r.name}</td>
                  <td className="pr-4">×{r.replicas}</td>
                  <td className="pr-4 text-muted">{r.image ?? ""}</td>
                  <td className="pr-4 text-muted">{r.gpus ? `${r.gpus} 卡` : ""}</td>
                  <td className="text-muted">{r.master ? "主" : ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      ) : null}
      <div className="grid gap-3 lg:grid-cols-[minmax(0,1fr)_22rem]">
        <Group
          label="YAML"
          hint="完整的 DevPod YAML，可以含变量"
          error={tooBig ? "内容超过 256 KiB" : undefined}
        >
          <YamlEditor
            ariaLabel="YAML"
            value={content}
            onChange={setContent}
            readOnly={!mine}
            minLines={24}
            maxLines={44}
            schema="devpod"
            templated
          />
        </Group>
        <div className="space-y-3">
          <VariablesTable
            content={content}
            decls={decls}
            onChange={onDecls}
            readOnly={!mine}
          />
          <section
            aria-label="基本信息"
            className="space-y-3 rounded-md border border-line p-2"
          >
            <div className="text-xs font-medium">基本信息</div>
            <Field label="标题">
              <Input
                aria-label="标题"
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                maxLength={80}
                readOnly={!mine}
              />
            </Field>
            <Field
              label="标识"
              hint={creating ? "保存后不能修改" : undefined}
              error={idError}
            >
              <div className="flex items-center rounded-md border border-line-strong bg-surface focus-within:border-accent">
                <span className="mono pl-2.5 text-sm text-faint">
                  {creating ? prefix : `${loaded!.owner}-`}
                </span>
                <input
                  aria-label="标识"
                  value={shownId}
                  onChange={(e) => setId(e.target.value)}
                  readOnly={!creating}
                  className="mono h-8 w-full bg-transparent pr-2.5 text-sm focus:outline-none read-only:text-muted"
                />
              </div>
            </Field>
            <Field label="说明">
              <Input
                aria-label="说明"
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                maxLength={500}
                readOnly={!mine}
              />
            </Field>
          </section>
          {mine && (
            <section
              aria-label="分享与公开"
              className="space-y-3 rounded-md border border-line p-2"
            >
              <div className="text-xs font-medium">分享与公开</div>
              <Field label="分享给" hint="用户名，逗号或空格分隔">
                <Input
                  aria-label="分享给"
                  value={share}
                  onChange={(e) => setShare(e.target.value)}
                  className="mono"
                  placeholder="alice, bob"
                />
              </Field>
              {shareGroups.length > 0 && (
                <fieldset className="space-y-1 text-xs">
                  <legend className="mb-1 text-muted">分享给用户组（组里的人都能看到并使用）</legend>
                  <div className="flex flex-wrap gap-x-4 gap-y-1">
                    {shareGroups.map((g) => (
                      <label key={g.name} className="inline-flex items-center gap-1.5">
                        <input
                          type="checkbox"
                          aria-label={`组 ${g.name}`}
                          checked={groupShares.includes(g.name)}
                          onChange={(e) =>
                            setGroupShares((cur) => (e.target.checked ? [...cur, g.name] : cur.filter((x) => x !== g.name)))
                          }
                        />
                        {groupLabel(g)}
                      </label>
                    ))}
                  </div>
                </fieldset>
              )}
              <label className="flex items-start gap-1.5 text-xs">
                <input
                  type="checkbox"
                  aria-label="公开"
                  checked={pub}
                  onChange={(e) => setPub(e.target.checked)}
                  className="mt-0.5"
                />
                <span>
                  公开
                  <span className="block text-[11px] text-faint">
                    所有登录用户都能看到并使用。
                  </span>
                </span>
              </label>
              <p className="text-[11px] text-faint">
                被分享的人只能查看、使用和另存为副本。他们创建的 DevPod
                归他们自己，按他们自己的权限和配额检查。
              </p>
            </section>
          )}
          {!creating && loaded && <MadeFrom name={loaded.name} />}
        </div>
      </div>
    </form>
  );
}
