import { useState } from "preact/hooks";
import { ago, api, appPath, dbPath, enc, fmt, navigate, toast, token, when, type Me } from "../lib";
import { KINDS, serviceForm, serviceWords, type Backup, type Project, type Service } from "../model";
import { Usage } from "../charts";
import { Button, Code, CopyButton, Empty, ErrorBox, Field, Hint, Input, Mark, Panel, SectionTitle, Select, Skeleton, Status, Table, confirmAction, useLoad } from "../ui";
import { scopeWords } from "./apps";

const schedule = (s: Service) => (s.backup_interval_hours ? `Backed up every ${s.backup_interval_hours} hours, keeping ${s.backup_keep}` : `Backed up by hand only, keeping ${s.backup_keep}`);

export function DatabasesList() {
  const { data, error, reload } = useLoad(() => api<Service[]>("GET", "/services"), [], (svs) => (svs.some((s) => s.status === "creating") ? 2500 : undefined));
  const [f, setF] = useState({ name: "", kind: "postgres", version: "" });
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={3} />;
  const create = async (e: Event) => {
    e.preventDefault();
    try {
      const body: Record<string, string> = { name: f.name.trim(), kind: f.kind };
      if (f.version.trim()) body.version = f.version.trim();
      const sv = await api<Service>("POST", "/services", body);
      toast(`Creating ${sv.name}…`);
      navigate(dbPath(sv.name));
    } catch (ex) {
      toast((ex as Error).message, true);
    }
  };
  return (
    <div class="grid max-w-5xl gap-8">
      <p class="text-ink-2">Parcel runs these databases next to your apps, hands apps their address, and backs them up on a schedule.</p>
      {data.length ? (
        <ul class="divide-y divide-line border-y border-line">
          {data.map((s) => (
            <li class="group relative grid grid-cols-[44px_minmax(0,1fr)] items-center gap-x-2 py-3 sm:grid-cols-[44px_minmax(0,1fr)_auto]">
              <Mark form={serviceForm(s.status)} label={serviceWords[s.status]} />
              <div class="min-w-0">
                <a href={dbPath(s.name)} class="text-lg font-bold text-ink no-underline after:absolute after:inset-0 group-hover:underline">
                  {s.name}
                </a>
                <div class="text-sm text-mute">
                  {KINDS[s.kind]} {s.version} · {s.links.length ? `used by ${s.links.map((l) => l.project).join(", ")}` : "not connected to an app"}
                </div>
              </div>
              <div class="col-start-2 text-xs text-mute sm:col-start-auto sm:text-right">{schedule(s)}</div>
            </li>
          ))}
        </ul>
      ) : (
        <Empty title="No databases yet">Create one below. Apps get its address as a variable when you connect them.</Empty>
      )}
      <Panel title="Create a database">
        <form onSubmit={create} class="flex flex-wrap items-end gap-3">
          <Field label="Name" class="min-w-[12rem] flex-1">
            <Input value={f.name} onInput={(e) => setF({ ...f, name: e.currentTarget.value })} placeholder="main" required pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" title="Lowercase letters, digits and dashes" autocomplete="off" spellcheck={false} />
          </Field>
          <Field label="Kind">
            <Select value={f.kind} onChange={(e) => setF({ ...f, kind: e.currentTarget.value })}>
              {Object.entries(KINDS).map(([k, l]) => (
                <option value={k}>{l}</option>
              ))}
            </Select>
          </Field>
          <Field label="Version" class="w-36">
            <Input value={f.version} onInput={(e) => setF({ ...f, version: e.currentTarget.value })} placeholder="Latest" />
          </Field>
          <Button kind="primary" type="submit">
            Create database
          </Button>
        </form>
      </Panel>
    </div>
  );
}

export function DatabaseDetail({ name, me }: { name: string; me: Me }) {
  const base = `/services/${enc(name)}`;
  const { data, error, reload } = useLoad(
    () => Promise.all([api<Service>("GET", base), api<Backup[]>("GET", `${base}/backups`), api<Project[]>("GET", "/projects")]),
    [name],
    ([sv, backups]) => (sv.status === "creating" || backups.some((b) => b.status === "running") ? 2500 : undefined),
  );
  const [conn, setConn] = useState("");
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={4} />;
  const [sv, backups, projects] = data;

  const download = async (b: Backup) => {
    const res = await fetch(`/api/v1${base}/backups/${b.id}/download`, { headers: { Authorization: "Bearer " + token() } });
    if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error || res.statusText);
    const fname = (res.headers.get("Content-Disposition") || "").match(/filename="([A-Za-z0-9._-]+)"/)?.[1] || `${b.id}.backup`;
    const a = document.createElement("a");
    a.download = fname;
    a.href = URL.createObjectURL(await res.blob());
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 10000);
  };
  const restore = async (b: Backup) => {
    const ok = await confirmAction({
      title: `Restore ${sv.name} from this backup?`,
      body: (
        <>
          <p>This replaces everything in the database with the backup from {when(b.created_at)}.</p>
          <p>Parcel takes a fresh backup first, so you can undo this.</p>
        </>
      ),
      confirm: "Restore",
      danger: true,
      typeToConfirm: sv.name,
    });
    if (!ok) return;
    toast("Restoring…");
    try {
      const r = await api<{ safety_backup: Backup }>("POST", `${base}/backups/${b.id}/restore`);
      toast(`Restored. The data from before is saved as backup ${r.safety_backup.id}.`);
    } finally {
      reload();
    }
  };

  return (
    <div class="grid max-w-5xl gap-8">
      <nav aria-label="Breadcrumb" class="-mt-2 text-sm text-mute">
        <a href="/databases" class="text-mute">
          Databases
        </a>{" "}
        / <span class="font-semibold text-ink">{sv.name}</span>
      </nav>

      <Panel>
        <div class="mb-4 flex flex-wrap items-center gap-x-4 gap-y-2">
          <Status form={serviceForm(sv.status)}>{serviceWords[sv.status]}</Status>
          <span class="text-lg font-semibold">
            {KINDS[sv.kind]} {sv.version}
          </span>
          <div class="ml-auto flex gap-2">
            {sv.status === "failed" && (
              <Button
                onClick={async () => {
                  await api("POST", `${base}/retry`);
                  toast("Starting again…");
                  reload();
                }}
              >
                Try again
              </Button>
            )}
            {sv.status === "running" && (
              <Button
                kind="primary"
                busyText="Starting…"
                onClick={async () => {
                  await api("POST", `${base}/backups`);
                  toast("Backup started");
                  reload();
                }}
              >
                Back up now
              </Button>
            )}
          </div>
        </div>
        {sv.error && (
          <p class="mb-4 rounded-md border border-fail bg-fail-wash px-4 py-3 text-sm text-fail-ink" role="alert">
            {sv.error}
          </p>
        )}
        <dl class="grid gap-x-8 gap-y-2 border-t border-line pt-4 text-sm sm:grid-cols-[auto_1fr]">
          <dt class="text-mute">Address inside Parcel</dt>
          <dd class="flex flex-wrap items-center gap-2">
            <Code>{conn || `${sv.host}:${sv.port}`}</Code>
            {conn ? (
              <CopyButton text={conn} />
            ) : (
              <Button
                kind="quiet"
                onClick={async () => {
                  const c = await api<{ url: string }>("GET", `${base}/credentials`);
                  setConn(c.url);
                }}
              >
                Show full address with password
              </Button>
            )}
          </dd>
          <dt class="text-mute">Apps read it from</dt>
          <dd class="font-mono">{sv.env_var}</dd>
          <dt class="text-mute">Created</dt>
          <dd title={when(sv.created_at)}>{ago(sv.created_at)}</dd>
        </dl>
      </Panel>

      <section>
        <SectionTitle>Connected apps</SectionTitle>
        <Links sv={sv} projects={projects} reload={reload} />
      </section>

      <section>
        <SectionTitle>Backups</SectionTitle>
        <BackupSchedule sv={sv} />
        {backups.length ? (
          <div class="mt-4">
            <Table head={["Taken", "Status", "Why", "Size", ""]}>
              {backups.map((b) => (
                <tr>
                  <td title={when(b.created_at)}>{ago(b.created_at)}</td>
                  <td>
                    <Status form={b.status === "done" ? "live" : b.status === "running" ? "move" : "fail"}>{{ done: "Saved", running: "In progress", failed: "Failed" }[b.status]}</Status>
                    {b.error && <div class="mt-0.5 text-xs text-fail-ink">{b.error}</div>}
                  </td>
                  <td class="text-mute">{b.trigger === "scheduled" ? "On schedule" : b.trigger === "manual" ? "By hand" : b.trigger === "pre-restore" ? "Before a restore" : b.trigger}</td>
                  <td class="whitespace-nowrap text-mute">{b.status === "done" ? `${fmt.bytes(b.size_bytes)}${b.remote_key ? " · copied offsite" : ""}` : ""}</td>
                  <td class="whitespace-nowrap text-right">
                    {b.status === "done" && (
                      <>
                        <Button kind="quiet" onClick={() => download(b)}>
                          Download
                        </Button>
                        <Button kind="quiet" onClick={() => restore(b)}>
                          Restore
                        </Button>
                      </>
                    )}
                    {b.status !== "running" && (
                      <Button
                        kind="quiet"
                        class="text-fail-ink"
                        onClick={async () => {
                          if (!(await confirmAction({ title: "Delete this backup?", body: <p>Removes the file, and its offsite copy if there is one. This can't be undone.</p>, confirm: "Delete backup", danger: true }))) return;
                          await api("DELETE", `${base}/backups/${b.id}`);
                          toast("Backup deleted");
                          reload();
                        }}
                      >
                        Delete
                      </Button>
                    )}
                  </td>
                </tr>
              ))}
            </Table>
          </div>
        ) : (
          <Hint>No backups yet.</Hint>
        )}
      </section>

      {sv.status === "running" && (
        <section>
          <SectionTitle>Usage</SectionTitle>
          <Usage scope="service" ref={sv.name} />
        </section>
      )}

      {me.role === "owner" && (
        <section>
          <SectionTitle>Delete</SectionTitle>
          <div class="flex flex-wrap items-center gap-4 rounded-lg border border-fail px-5 py-4">
            <p class="min-w-0 flex-1 text-sm">Deleting removes the database, all its data and every backup, including offsite copies. This can't be undone.</p>
            <Button
              kind="danger"
              onClick={async () => {
                const ok = await confirmAction({ title: `Delete ${sv.name} for good?`, body: <p>All data and every backup will be gone. Apps using it will fail to connect.</p>, confirm: "Delete database", danger: true, typeToConfirm: sv.name });
                if (!ok) return;
                await api("DELETE", `${base}?force=true`);
                toast(`Deleted ${sv.name}`);
                navigate("/databases");
              }}
            >
              Delete database
            </Button>
          </div>
        </section>
      )}
    </div>
  );
}

function Links({ sv, projects, reload }: { sv: Service; projects: Project[]; reload: () => void }) {
  const base = `/services/${enc(sv.name)}`;
  const free = projects.filter((p) => !sv.links.some((l) => l.project === p.name));
  const [f, setF] = useState({ project: "", env_prefix: "", scope: "all" });
  const project = f.project || free[0]?.name || "";
  return (
    <div class="grid gap-4">
      {sv.links.length > 0 && (
        <Table head={["App", "Reads it from", "For", ""]}>
          {sv.links.map((l) => (
            <tr>
              <td>
                <a href={appPath(l.project)} class="font-semibold text-ink">
                  {l.project}
                </a>
              </td>
              <td class="font-mono">{l.env_prefix + sv.env_var}</td>
              <td>{scopeWords(l.scope)}</td>
              <td class="text-right">
                <Button
                  kind="quiet"
                  class="text-fail-ink"
                  onClick={async () => {
                    if (!(await confirmAction({ title: `Disconnect ${l.project}?`, body: <p>{l.project} keeps working until it next deploys or restarts, then loses access.</p>, confirm: "Disconnect", danger: true }))) return;
                    await api("DELETE", `${base}/links/${enc(l.project)}`);
                    toast(`Disconnected. Restart ${l.project} to apply.`);
                    reload();
                  }}
                >
                  Disconnect
                </Button>
              </td>
            </tr>
          ))}
        </Table>
      )}
      {free.length > 0 ? (
        <form
          class="flex flex-wrap items-end gap-3 rounded-lg bg-sheet px-4 py-3"
          onSubmit={async (e) => {
            e.preventDefault();
            try {
              await api("POST", `${base}/links`, { ...f, project });
              toast(`Connected. Restart ${project} to apply.`);
              setF({ project: "", env_prefix: "", scope: "all" });
              reload();
            } catch (ex) {
              toast((ex as Error).message, true);
            }
          }}
        >
          <Field label="Connect an app">
            <Select value={project} onChange={(e) => setF({ ...f, project: e.currentTarget.value })}>
              {free.map((p) => (
                <option value={p.name}>{p.name}</option>
              ))}
            </Select>
          </Field>
          <Field label="For">
            <Select value={f.scope} onChange={(e) => setF({ ...f, scope: e.currentTarget.value })}>
              {["all", "production", "preview"].map((s) => (
                <option value={s}>{scopeWords(s)}</option>
              ))}
            </Select>
          </Field>
          <Field label="Name prefix (optional)" class="w-48">
            <Input value={f.env_prefix} onInput={(e) => setF({ ...f, env_prefix: e.currentTarget.value })} pattern="([A-Z][A-Z0-9_]*_)?" placeholder="e.g. CACHE_" class="font-mono" />
          </Field>
          <Button type="submit">Connect</Button>
        </form>
      ) : (
        !sv.links.length && <Hint>There are no apps to connect yet.</Hint>
      )}
    </div>
  );
}

function BackupSchedule({ sv }: { sv: Service }) {
  const [every, setEvery] = useState(String(sv.backup_interval_hours));
  const [keep, setKeep] = useState(String(sv.backup_keep));
  return (
    <form
      class="flex flex-wrap items-end gap-3"
      onSubmit={async (e) => {
        e.preventDefault();
        try {
          await api("PATCH", `/services/${enc(sv.name)}`, { backup_interval_hours: Number(every), backup_keep: Number(keep) });
          toast("Backup schedule saved");
        } catch (ex) {
          toast((ex as Error).message, true);
        }
      }}
    >
      <Field label="Back up every (hours)" class="w-48">
        <Input type="number" min={0} value={every} onInput={(e) => setEvery(e.currentTarget.value)} />
      </Field>
      <Field label="Backups to keep" class="w-48">
        <Input type="number" min={1} value={keep} onInput={(e) => setKeep(e.currentTarget.value)} />
      </Field>
      <Button type="submit">Save schedule</Button>
      <p class="basis-full text-sm text-mute">Set hours to 0 to back up by hand only. Older backups beyond the number kept are removed.</p>
    </form>
  );
}
