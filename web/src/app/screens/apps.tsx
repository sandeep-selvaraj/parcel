import { useState } from "preact/hooks";
import { ago, api, appPath, bare, dbPath, enc, navigate, safeURL, toast } from "../lib";
import { KINDS, appState, deployForm, deployWords, explain, inFlight, sourceWords, type AppState, type Deployment, type Project } from "../model";
import { Usage } from "../charts";
import {
  Button,
  Code,
  Empty,
  ErrorBox,
  Ext,
  Field,
  Hint,
  Input,
  LinkButton,
  Mark,
  Panel,
  RouteLine,
  SectionTitle,
  Select,
  Skeleton,
  Status,
  Table,
  Tabs,
  confirmAction,
  cx,
  useLoad,
} from "../ui";

export type AppRow = { project: Project; deps: Deployment[]; state: AppState };

export async function loadApps(): Promise<AppRow[]> {
  const projects = await api<Project[]>("GET", "/projects");
  const deps = await Promise.all(projects.map((p) => api<Deployment[]>("GET", `/projects/${enc(p.name)}/deployments?limit=10`).catch(() => [])));
  return projects.map((project, i) => ({ project, deps: deps[i], state: appState(deps[i]) }));
}

export const anyInFlight = (rows: AppRow[]) => rows.some((r) => r.deps.some(inFlight));

export const repoLabel = (u: string) => u.replace(/^https?:\/\//, "").replace(/\.git$/, "");

export function whenWords(s: AppState) {
  const d = s.latest;
  if (!d) return "";
  if (s.form === "move") return `Started ${ago(d.created_at)}`;
  if (s.form === "fail") return `Failed ${ago(d.created_at)}`;
  if (s.form === "live") return `Deployed ${ago(s.live!.created_at)}`;
  return `Stopped ${ago(d.created_at)}`;
}

// The same five things for every app: status, name, sentence, address, when.
export function AppRows({ rows }: { rows: AppRow[] }) {
  return (
    <ul class="divide-y divide-line border-y border-line">
      {rows.map(({ project: p, state: s }) => {
        const url = safeURL(s.live?.url);
        return (
          <li class="group relative grid grid-cols-[44px_minmax(0,1fr)] items-center gap-x-2 py-3 sm:grid-cols-[44px_minmax(0,1fr)_auto_10rem]">
            <Mark form={s.form} label={s.sentence} />
            <div class="min-w-0">
              <a href={appPath(p.name)} class="text-lg font-bold text-ink no-underline after:absolute after:inset-0 group-hover:underline">
                {p.name}
              </a>
              <div class="truncate text-sm text-mute">{s.sentence}</div>
            </div>
            <div class="relative col-start-2 text-sm sm:col-start-auto">{url ? <Ext href={url}>{bare(url)}</Ext> : <span class="text-mute">No address yet</span>}</div>
            <div class="col-start-2 text-xs text-mute sm:col-start-auto sm:text-right">{whenWords(s)}</div>
          </li>
        );
      })}
    </ul>
  );
}

export function AppsList() {
  const { data, error, reload } = useLoad(loadApps, [], (rows) => (anyInFlight(rows) ? 5000 : 30000));
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={4} />;
  if (!data.length) return <FirstApp />;
  return (
    <div class="max-w-5xl">
      <p class="mb-4 text-ink-2">{data.length === 1 ? "1 app on this server." : `${data.length} apps on this server.`} Select one to see its deployments, address and settings.</p>
      <AppRows rows={data} />
    </div>
  );
}

export const FirstApp = () => (
  <Empty
    title="No apps yet"
    art={<img src="/parcelus.svg" alt="" width="112" height="112" class="mx-auto mb-4 block rounded-[28px]" />}
    action={
      <LinkButton href="/new" kind="primary">
        Deploy your first app
      </LinkButton>
    }
  >
    Point Parcel at a git repository or a Docker image and it builds, runs and gives your app an address. Developers can also run <Code>parcel deploy</Code> in an app's folder.
  </Empty>
);

// ---- one app ----

const TABS = [
  ["deployments", "Deployments"],
  ["previews", "Previews"],
  ["domains", "Domains"],
  ["env", "Variables"],
  ["databases", "Databases"],
  ["usage", "Usage"],
  ["settings", "Settings"],
] as const;

export function AppDetail({ name, tab }: { name: string; tab: string }) {
  const base = `/projects/${enc(name)}`;
  const { data, error, reload } = useLoad(
    () => Promise.all([api<Project>("GET", base), api<Deployment[]>("GET", `${base}/deployments?limit=50`)]),
    [name],
    ([, deps]) => (deps.some(inFlight) ? 3000 : undefined),
  );
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={4} />;
  const [project, deps] = data;
  const s = appState(deps);
  const url = safeURL(s.live?.url);

  const deploy = async () => {
    const d = await api<Deployment>("POST", `${base}/deployments`);
    navigate(`/deployments/${d.id}`);
  };
  const restart = async () => {
    const ok = await confirmAction({
      title: `Restart ${name}?`,
      body: <p>Starts the live version again with the current variables and databases. Nothing is rebuilt, and the current one keeps serving until the new one is ready.</p>,
      confirm: "Restart",
    });
    if (!ok) return;
    const d = await api<Deployment>("POST", `${base}/redeploy`);
    navigate(`/deployments/${d.id}`);
  };
  const canPull = !!project.git_url || project.build_type === "image";
  const current = (TABS.find(([id]) => id === tab) ?? TABS[0])[0];

  return (
    <div class="max-w-6xl">
      {s.form === "fail" && s.latest && (
        <Plate
          title="Needs you"
          text="The latest deploy failed."
          sub={[explain(s.latest.error), s.live ? "The previous version is still live." : "Nothing is running yet."].filter(Boolean).join(" ")}
          actions={
            <>
              {canPull && (
                <Button kind="onplate" onClick={deploy} busyText="Starting…">
                  Try again
                </Button>
              )}
              <LinkButton kind="onplate-primary" href={`/deployments/${s.latest.id}`}>
                See what went wrong
              </LinkButton>
            </>
          }
        />
      )}
      <div class="mb-6 flex flex-wrap items-start gap-x-8 gap-y-4">
        <div class="grid min-w-0 gap-1.5">
          <div class="flex items-center gap-3">
            <Mark form={s.form} />
            <span class="text-lg font-semibold">{s.sentence}</span>
          </div>
          <div class="flex flex-wrap gap-x-5 gap-y-1 text-sm text-mute">
            <span>{url ? <Ext href={url}>{bare(url)}</Ext> : "No address yet"}</span>
            {project.git_url && (
              <span>
                From {repoLabel(project.git_url)} · {project.prod_branch}
              </span>
            )}
            {project.repo_url && (
              <span>
                From github.com/{project.repo_url} · {project.prod_branch}
              </span>
            )}
            {project.build_type === "image" && project.image && <span>Image {project.image}</span>}
          </div>
        </div>
        <div class="ml-auto flex flex-wrap gap-2">
          {url && (
            <a href={url} target="_blank" rel="noopener noreferrer" class="inline-flex items-center rounded-md border border-line-strong px-3.5 py-2 text-sm font-semibold text-ink no-underline hover:border-mute">
              Visit
            </a>
          )}
          {s.live && (
            <Button onClick={restart} title="Start the live version again with current variables and databases; no rebuild">
              Restart
            </Button>
          )}
          {canPull && (
            <Button kind={s.live ? "secondary" : "primary"} onClick={deploy} busyText="Starting…" title={project.git_url ? `Build the newest commit of ${project.prod_branch}` : `Pull ${project.image} again and run it`}>
              {project.git_url ? "Deploy latest" : "Pull and deploy"}
            </Button>
          )}
        </div>
      </div>
      {s.form === "move" && s.latest && (
        <Panel class="mb-6">
          <a href={`/deployments/${s.latest.id}`} class="mb-4 block text-sm font-semibold text-ink">
            {s.sentence} · started {ago(s.latest.created_at)} · watch the build log
          </a>
          <RouteLine dep={s.latest} />
        </Panel>
      )}
      <Tabs current={current} items={TABS.map(([id, label]) => [id, label, appPath(name, id === "deployments" ? "" : id)])} />
      {current === "deployments" && <DeploymentsTab deps={deps} reload={reload} />}
      {current === "previews" && <PreviewsTab name={name} />}
      {current === "domains" && <DomainsTab name={name} />}
      {current === "env" && <EnvTab name={name} />}
      {current === "databases" && <LinkedDatabasesTab name={name} />}
      {current === "usage" && <Usage scope="project" ref={name} />}
      {current === "settings" && <SettingsTab project={project} reload={reload} />}
    </div>
  );
}

// Plate is the one reversed "Needs you" panel a screen may carry.
export function Plate({ title, text, sub, actions }: { title: string; text: preact.ComponentChildren; sub?: string; actions?: preact.ComponentChildren }) {
  return (
    <section class="mb-6" aria-label={title}>
      <SectionTitle>{title}</SectionTitle>
      <div class="flex flex-wrap items-center gap-4 rounded-lg bg-plate px-5 py-4 text-plate-ink">
        <Mark form="fail" />
        <div class="min-w-0 flex-1">
          <h3 class="text-lg font-bold">{text}</h3>
          {sub && <p class="mt-0.5 text-plate-mute">{sub}</p>}
        </div>
        {actions && <div class="flex flex-none flex-wrap gap-2">{actions}</div>}
      </div>
    </section>
  );
}

function DeploymentsTab({ deps, reload }: { deps: Deployment[]; reload: () => void }) {
  if (!deps.length) return <Empty title="No deployments yet">Use Deploy latest above, or push to the connected repository.</Empty>;
  const rollback = async (d: Deployment) => {
    const ok = await confirmAction({
      title: "Make this version live again?",
      body: <p>Parcel switches {d.preview_key ? `preview ${d.preview_key}` : "production"} back to this version once it starts. The current version stays available to switch back to.</p>,
      confirm: "Roll back",
    });
    if (!ok) return;
    const nd = await api<Deployment>("POST", `/deployments/${d.id}/rollback`);
    toast("Rolling back");
    navigate(`/deployments/${nd.id}`);
    reload();
  };
  return (
    <Table head={["Status", "Where", "Source", "When", ""]}>
      {deps.map((d) => {
        const url = d.status === "ready" ? safeURL(d.url) : undefined;
        return (
          <tr class="hover:bg-sheet">
            <td>
              <a href={`/deployments/${d.id}`} class="no-underline">
                <Status form={deployForm(d.status)}>{deployWords[d.status]}</Status>
              </a>
            </td>
            <td>{d.preview_key ? `Preview · ${d.preview_key}` : "Production"}</td>
            <td class="max-w-[22rem] truncate">{sourceWords(d)}</td>
            <td class="whitespace-nowrap text-mute">{ago(d.created_at)}</td>
            <td class="whitespace-nowrap text-right">
              <div class="flex justify-end gap-1">
                {url && (
                  <a href={url} target="_blank" rel="noopener noreferrer" class="rounded-md px-2 py-1.5 text-sm font-semibold text-info">
                    Visit
                  </a>
                )}
                {d.status === "superseded" && !d.artifact_removed && (
                  <Button kind="quiet" onClick={() => rollback(d)}>
                    Roll back
                  </Button>
                )}
                <a href={`/deployments/${d.id}`} class="rounded-md px-2 py-1.5 text-sm font-semibold text-ink-2 hover:text-ink">
                  Details
                </a>
              </div>
            </td>
          </tr>
        );
      })}
    </Table>
  );
}

type Preview = { key: string; pr_number?: number; latest: Deployment; live: boolean; url?: string };

function PreviewsTab({ name }: { name: string }) {
  const base = `/projects/${enc(name)}/previews`;
  const { data, error, reload } = useLoad(() => api<Preview[]>("GET", base), [name]);
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton />;
  if (!data.length)
    return (
      <Empty title="No previews open">
        A preview is a temporary copy of the app for reviewing a change before it goes live. They open for pull requests on a connected repository, or with <Code>parcel deploy --branch</Code>.
      </Empty>
    );
  return (
    <Table head={["Preview", "Latest version", "Address", ""]}>
      {data.map((p) => {
        const url = p.live ? safeURL(p.url) : undefined;
        return (
          <tr>
            <td class="font-semibold">
              {p.key}
              {p.pr_number ? <span class="font-normal text-mute"> · PR #{p.pr_number}</span> : null}
            </td>
            <td>
              <a href={`/deployments/${p.latest.id}`} class="no-underline">
                <Status form={deployForm(p.latest.status)}>{deployWords[p.latest.status]}</Status>
              </a>
            </td>
            <td>{url ? <Ext href={url}>{bare(url)}</Ext> : <span class="text-mute">Not live yet</span>}</td>
            <td class="text-right">
              <Button
                kind="danger"
                onClick={async () => {
                  if (!(await confirmAction({ title: `Take preview ${p.key} down?`, body: <p>Its address stops working. The pull request itself is not affected.</p>, confirm: "Take down", danger: true }))) return;
                  await api("DELETE", `${base}/${enc(p.key)}`);
                  toast(`Preview ${p.key} is down`);
                  reload();
                }}
              >
                Take down
              </Button>
            </td>
          </tr>
        );
      })}
    </Table>
  );
}

type Domain = { hostname: string; verified: boolean; last_error?: string; dns: { type: string; name: string; value: string }[] };

function DomainsTab({ name }: { name: string }) {
  const base = `/projects/${enc(name)}/domains`;
  const { data, error, reload } = useLoad(() => api<Domain[]>("GET", base), [name]);
  const [host, setHost] = useState("");
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton />;
  return (
    <div class="grid max-w-4xl gap-4">
      <form
        class="flex flex-wrap items-end gap-3"
        onSubmit={async (e) => {
          e.preventDefault();
          try {
            const d = await api<Domain>("POST", base, { hostname: host.trim() });
            toast(d.verified ? `${d.hostname} is live` : `Added ${d.hostname}. Set up DNS below.`);
            setHost("");
            reload();
          } catch (ex) {
            toast((ex as Error).message, true);
          }
        }}
      >
        <Field label="Add your own domain" class="min-w-[16rem] flex-1">
          <Input value={host} onInput={(e) => setHost(e.currentTarget.value)} placeholder="www.example.com" required autocomplete="off" spellcheck={false} />
        </Field>
        <Button kind="primary" type="submit">
          Add domain
        </Button>
      </form>
      {!data.length && <Hint>Your own domain serves the live version once its DNS points at this server. Parcel gets the HTTPS certificate for you.</Hint>}
      {data.map((d) => (
        <Panel
          title={
            <span class="flex flex-wrap items-center gap-3">
              {d.verified ? <Ext href={"https://" + d.hostname}>{d.hostname}</Ext> : d.hostname}
              <Status form={d.verified ? "live" : "move"}>{d.verified ? "Working" : "Waiting for DNS"}</Status>
            </span>
          }
          actions={
            <>
              {!d.verified && (
                <Button
                  onClick={async () => {
                    const r = await api<Domain>("POST", `${base}/${enc(d.hostname)}/verify`);
                    toast(r.verified ? `${r.hostname} is working` : "DNS isn't pointing here yet. Changes can take up to an hour.", !r.verified);
                    reload();
                  }}
                  busyText="Checking…"
                >
                  Check now
                </Button>
              )}
              <Button
                kind="danger"
                onClick={async () => {
                  if (!(await confirmAction({ title: `Remove ${d.hostname}?`, body: <p>The app stops answering on this domain.</p>, confirm: "Remove", danger: true }))) return;
                  await api("DELETE", `${base}/${enc(d.hostname)}`);
                  toast("Removed");
                  reload();
                }}
              >
                Remove
              </Button>
            </>
          }
        >
          {!d.verified && (
            <>
              <p class="mb-3 text-sm text-ink-2">Add {d.dns.length === 1 ? "this record" : "these records"} where you bought the domain, then press Check now.</p>
              {d.last_error && <p class="mb-3 text-sm text-move-ink">Last check: {d.last_error}</p>}
              <Table head={["Type", "Name", "Value"]}>
                {d.dns.map((r) => (
                  <tr>
                    <td>{r.type}</td>
                    <td class="font-mono">{r.name}</td>
                    <td class="break-all font-mono">{r.value}</td>
                  </tr>
                ))}
              </Table>
            </>
          )}
        </Panel>
      ))}
    </div>
  );
}

type EnvVar = { key: string; value: string };

function EnvTab({ name }: { name: string }) {
  return (
    <div class="grid max-w-4xl gap-8">
      <EnvScope name={name} scope="production" title="Live version" />
      <EnvScope name={name} scope="preview" title="Previews" />
      <Hint>Values are stored encrypted. Changes apply the next time the app deploys or restarts.</Hint>
    </div>
  );
}

function EnvScope({ name, scope, title }: { name: string; scope: string; title: string }) {
  const base = `/projects/${enc(name)}/env`;
  const { data, error, reload } = useLoad(() => api<EnvVar[]>("GET", `${base}?scope=${scope}`), [name, scope]);
  const [k, setK] = useState("");
  const [v, setV] = useState("");
  const [shown, setShown] = useState<Set<string>>(new Set());
  if (error) return <ErrorBox error={error} retry={reload} />;
  return (
    <section>
      <SectionTitle>{title}</SectionTitle>
      {!data ? (
        <Skeleton rows={2} />
      ) : (
        <div class="overflow-hidden rounded-lg border border-line">
          {data.length > 0 && (
            <ul class="divide-y divide-line">
              {data.map((x) => (
                <li class="grid grid-cols-[minmax(0,14rem)_minmax(0,1fr)_auto] items-center gap-3 px-4 py-2.5 text-sm">
                  <span class="truncate font-mono font-semibold">{x.key}</span>
                  <span class="truncate font-mono text-ink-2">{shown.has(x.key) ? x.value : "••••••••"}</span>
                  <span class="flex gap-1">
                    <Button
                      kind="quiet"
                      onClick={() => {
                        const n = new Set(shown);
                        n.has(x.key) ? n.delete(x.key) : n.add(x.key);
                        setShown(n);
                      }}
                    >
                      {shown.has(x.key) ? "Hide" : "Show"}
                    </Button>
                    <Button
                      kind="quiet"
                      class="text-fail-ink"
                      onClick={async () => {
                        if (!(await confirmAction({ title: `Delete ${x.key}?`, body: <p>The app keeps the old value until it next deploys or restarts.</p>, confirm: "Delete", danger: true }))) return;
                        await api("DELETE", `${base}/${enc(x.key)}?scope=${scope}`);
                        toast(`Deleted ${x.key}. Restart the app to apply.`);
                        reload();
                      }}
                    >
                      Delete
                    </Button>
                  </span>
                </li>
              ))}
            </ul>
          )}
          <form
            class={cx("flex flex-wrap items-end gap-3 bg-sheet px-4 py-3", data.length > 0 && "border-t border-line")}
            onSubmit={async (e) => {
              e.preventDefault();
              try {
                await api("PUT", `${base}/${enc(k)}?scope=${scope}`, { value: v });
                toast(`Saved ${k}. Restart the app to apply.`);
                setK("");
                setV("");
                reload();
              } catch (ex) {
                toast((ex as Error).message, true);
              }
            }}
          >
            <Field label="Name" class="w-56">
              <Input value={k} onInput={(e) => setK(e.currentTarget.value)} placeholder="API_KEY" required pattern="[A-Za-z_][A-Za-z0-9_]*" title="Letters, digits and _; not starting with a digit" spellcheck={false} autocomplete="off" class="font-mono" />
            </Field>
            <Field label="Value" class="min-w-[12rem] flex-1">
              <Input value={v} onInput={(e) => setV(e.currentTarget.value)} spellcheck={false} autocomplete="off" class="font-mono" />
            </Field>
            <Button type="submit">Add variable</Button>
          </form>
        </div>
      )}
    </section>
  );
}

function LinkedDatabasesTab({ name }: { name: string }) {
  const { data, error, reload } = useLoad(() => api<{ service: string; kind: string; env_prefix: string; scope: string }[]>("GET", `/projects/${enc(name)}/services`), [name]);
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={2} />;
  if (!data.length)
    return (
      <Empty title="No databases connected" action={<LinkButton href="/databases">Go to databases</LinkButton>}>
        Connect a database from its page and Parcel hands this app the address as a variable.
      </Empty>
    );
  return (
    <div class="max-w-4xl">
      <Table head={["Database", "The app reads it from", "Used by"]}>
        {data.map((l) => (
          <tr>
            <td>
              <a href={dbPath(l.service)} class="font-semibold text-ink">
                {l.service}
              </a>
              <span class="text-mute"> · {KINDS[l.kind] ?? l.kind}</span>
            </td>
            <td class="font-mono">{l.env_prefix + (l.kind === "redis" ? "REDIS_URL" : "DATABASE_URL")}</td>
            <td>{scopeWords(l.scope)}</td>
          </tr>
        ))}
      </Table>
      <Hint>After connecting or disconnecting a database, restart the app to apply.</Hint>
    </div>
  );
}

export const scopeWords = (s: string) => ({ all: "Live version and previews", production: "Live version only", preview: "Previews only" })[s] ?? s;

const BUILD_TYPES: [Project["build_type"], string][] = [
  ["auto", "Automatic: use the Dockerfile if there is one, otherwise detect"],
  ["dockerfile", "Dockerfile"],
  ["static", "Static website (HTML, CSS and JavaScript files)"],
  ["image", "Run a ready-made Docker image"],
];

function SettingsTab({ project, reload }: { project: Project; reload: () => void }) {
  const [f, setF] = useState({
    build_type: project.build_type,
    image: project.image ?? "",
    port: String(project.port || ""),
    root_dir: project.root_dir ?? "",
    build_command: project.build_command ?? "",
    output_dir: project.output_dir ?? "",
    git_url: project.git_url ?? "",
    repo: project.repo_url ?? "",
    prod_branch: project.prod_branch,
  });
  const set = (k: keyof typeof f) => (e: Event) => setF({ ...f, [k]: (e.currentTarget as HTMLInputElement).value });
  const save = async (e: Event) => {
    e.preventDefault();
    try {
      await api("PATCH", `/projects/${enc(project.name)}`, { ...f, port: Number(f.port) || 0 });
      toast("Saved. Applies to the next deploy.");
      reload();
    } catch (ex) {
      toast((ex as Error).message, true);
    }
  };
  const isImage = f.build_type === "image";
  const isStatic = f.build_type === "static";
  return (
    <form onSubmit={save} class="grid max-w-3xl gap-8">
      <fieldset class="grid gap-4">
        <legend class="mb-3 text-xs font-bold uppercase tracking-[0.06em] text-mute">Where the code comes from</legend>
        <Field label="Git repository address" hint="A public repository. Deploy latest builds its newest commit.">
          <Input type="url" value={f.git_url} onInput={set("git_url")} placeholder="https://github.com/owner/repo" />
        </Field>
        <div class="grid gap-4 sm:grid-cols-2">
          <Field label="Branch to deploy" hint="Changes here go live">
            <Input value={f.prod_branch} onInput={set("prod_branch")} required />
          </Field>
          <Field label="GitHub repository" hint="Deploys on every push; needs the Parcel GitHub App">
            <Input value={f.repo} onInput={set("repo")} placeholder="owner/repo" />
          </Field>
        </div>
      </fieldset>
      <fieldset class="grid gap-4">
        <legend class="mb-3 text-xs font-bold uppercase tracking-[0.06em] text-mute">How it's built</legend>
        <Field label="Build">
          <Select value={f.build_type} onChange={set("build_type")}>
            {BUILD_TYPES.map(([v, l]) => (
              <option value={v}>{l}</option>
            ))}
          </Select>
        </Field>
        {isImage ? (
          <Field label="Image" hint="From Docker Hub or any public registry">
            <Input value={f.image} onInput={set("image")} placeholder="nginx:alpine" />
          </Field>
        ) : (
          <Field label="App folder" hint="Leave empty if the app is at the top of the repository">
            <Input value={f.root_dir} onInput={set("root_dir")} placeholder="." />
          </Field>
        )}
        {isStatic && (
          <div class="grid gap-4 sm:grid-cols-2">
            <Field label="Build command" hint="Optional; runs before the files are collected">
              <Input value={f.build_command} onInput={set("build_command")} placeholder="npm run build" class="font-mono" />
            </Field>
            <Field label="Output folder" hint="Usually dist, build or public">
              <Input value={f.output_dir} onInput={set("output_dir")} placeholder="Detect automatically" class="font-mono" />
            </Field>
          </div>
        )}
      </fieldset>
      {!isStatic && (
        <fieldset class="grid gap-4">
          <legend class="mb-3 text-xs font-bold uppercase tracking-[0.06em] text-mute">How it runs</legend>
          <Field label="Port" hint="The port the app listens on inside its container" class="max-w-xs">
            <Input type="number" min={1} max={65535} value={f.port} onInput={set("port")} />
          </Field>
        </fieldset>
      )}
      <div>
        <Button kind="primary" type="submit">
          Save settings
        </Button>
        <Hint>Changes apply the next time the app deploys.</Hint>
      </div>
    </form>
  );
}
