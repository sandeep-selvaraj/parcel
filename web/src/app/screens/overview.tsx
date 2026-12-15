import { ago, api, dbPath, fmt, navigate } from "../lib";
import { KINDS, explain, inFlight, serviceForm, sourceWords, type Deployment, type Service, type System } from "../model";
import { Button, Capacity, ErrorBox, KeyPanel, LinkButton, Mark, Panel, RouteLine, SectionTitle, Skeleton, useLoad } from "../ui";
import { AppRows, FirstApp, Plate, anyInFlight, loadApps, type AppRow } from "./apps";

type Data = { apps: AppRow[]; services: Service[]; system: System | null };

const load = async (): Promise<Data> => {
  const [apps, services, system] = await Promise.all([loadApps(), api<Service[]>("GET", "/services"), api<System>("GET", "/system").catch(() => null)]);
  return { apps, services, system };
};

export function Overview() {
  const { data, error, reload } = useLoad(load, [], (d) => (anyInFlight(d.apps) || d.services.some((s) => s.status === "creating") ? 5000 : 30000));
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={5} />;
  const { apps, services, system } = data;

  const moving = apps.flatMap((a) => a.deps.filter(inFlight).map((d) => ({ app: a, d })));
  return (
    <div class="grid gap-7 xl:grid-cols-[minmax(0,1fr)_22.5rem]">
      <section class="min-w-0">
        <NeedsYou data={data} />
        {moving.length > 0 && (
          <>
            <SectionTitle>On the way</SectionTitle>
            <div class="grid gap-3">
              {moving.map(({ app, d }) => (
                <a href={`/deployments/${d.id}`} class="block rounded-lg border border-line px-5 py-4 text-ink no-underline hover:border-line-strong">
                  <div class="mb-4 flex flex-wrap items-baseline gap-x-2.5">
                    <strong class="text-lg">{app.project.name}</strong>
                    <span class="text-sm text-mute">
                      {d.environment === "preview" ? `preview ${d.preview_key} · ` : ""}
                      {sourceWords(d) || "new version"} · started {ago(d.created_at)}
                    </span>
                  </div>
                  <RouteLine dep={d} />
                </a>
              ))}
            </div>
          </>
        )}
        <SectionTitle actions={apps.length > 0 && <a href="/apps" class="text-sm font-semibold text-info">All apps</a>}>Apps</SectionTitle>
        {apps.length ? <AppRows rows={apps} /> : <FirstApp />}
      </section>
      <aside class="grid content-start gap-4.5">
        <KeyPanel />
        <ServerCard system={system} />
        <Panel title="Databases" actions={<a href="/databases" class="text-sm font-semibold text-info">{services.length ? "All" : "Add one"}</a>}>
          {services.length ? (
            <ul class="divide-y divide-line">
              {services.map((s) => (
                <li class="flex items-center gap-3 py-2 first:pt-0 last:pb-0">
                  <Mark form={serviceForm(s.status)} small />
                  <div class="min-w-0">
                    <a href={dbPath(s.name)} class="font-bold text-ink">
                      {s.name}
                    </a>
                    <small class="block truncate text-xs text-mute">
                      {KINDS[s.kind]} · {s.links.length ? `used by ${s.links.map((l) => l.project).join(", ")}` : "not connected to an app"}
                    </small>
                  </div>
                </li>
              ))}
            </ul>
          ) : (
            <p class="text-sm text-mute">None yet. Parcel can run PostgreSQL, MySQL or Redis for your apps, with backups.</p>
          )}
        </Panel>
      </aside>
    </div>
  );
}

// NeedsYou gathers everything broken into one plate.
function NeedsYou({ data }: { data: Data }) {
  const items: { text: string; sub?: string; href: string; action: string; retry?: () => Promise<unknown> }[] = [];
  for (const a of data.apps) {
    const s = a.state;
    if (s.form === "fail" && s.latest) {
      const p = a.project;
      items.push({
        text: `${p.name}'s latest deploy failed.`,
        sub: [explain(s.latest.error), s.live ? "The previous version is still live." : "Nothing is running."].filter(Boolean).join(" "),
        href: `/deployments/${s.latest.id}`,
        action: "See what went wrong",
        retry:
          p.git_url || p.build_type === "image"
            ? async () => {
                const d = await api<Deployment>("POST", `/projects/${encodeURIComponent(p.name)}/deployments`);
                navigate(`/deployments/${d.id}`);
              }
            : undefined,
      });
    }
  }
  for (const s of data.services) if (s.status === "failed") items.push({ text: `Database ${s.name} failed to start.`, sub: s.error, href: dbPath(s.name), action: "Open database" });
  const t = data.system?.tunnel;
  if (t && t.state !== "healthy") items.push({ text: "The Cloudflare Tunnel is down, so apps can't be reached from the internet.", sub: t.error, href: "/server", action: "Open server" });
  const u = data.system?.usage;
  if (u?.disk_total && u.disk_used / u.disk_total >= 0.85)
    items.push({ text: `Storage is ${Math.round((u.disk_used / u.disk_total) * 100)}% full.`, sub: "Builds fail when it runs out.", href: "/server", action: "Free up space" });
  if (!items.length) return null;
  const [first, ...rest] = items;
  return (
    <>
      <Plate
        title={items.length > 1 ? `Needs you · ${items.length} things` : "Needs you"}
        text={first.text}
        sub={first.sub}
        actions={
          <>
            {first.retry && (
              <Button kind="onplate" onClick={first.retry} busyText="Starting…">
                Try again
              </Button>
            )}
            <LinkButton kind="onplate-primary" href={first.href}>
              {first.action}
            </LinkButton>
          </>
        }
      />
      {rest.length > 0 && (
        <ul class="-mt-6 mb-6 divide-y divide-line rounded-b-lg border border-t-0 border-line text-sm">
          {rest.map((x) => (
            <li class="flex flex-wrap items-center gap-3 px-5 py-2.5">
              <Mark form="fail" small />
              <span class="min-w-0 flex-1">
                {x.text} {x.sub && <span class="text-mute">{x.sub}</span>}
              </span>
              <a href={x.href} class="font-semibold text-info">
                {x.action}
              </a>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

function ServerCard({ system }: { system: System | null }) {
  if (!system) return null;
  const u = system.usage;
  const up = system.update;
  const version = up?.available ? `${system.version} · ${up.latest!.version} is out` : up?.latest ? `${system.version} · up to date` : system.version;
  return (
    <Panel title="This server" actions={<a href="/server" class="text-sm font-semibold text-info">Details</a>}>
      <div class="grid gap-3">
        {u?.disk_total ? <Capacity label="Storage" used={u.disk_used} total={u.disk_total} format={fmt.bytes} /> : null}
        {u?.mem_limit ? <Capacity label="Memory" used={u.mem_bytes} total={u.mem_limit} format={fmt.bytes} /> : null}
        <div class="flex justify-between text-sm">
          <span>Parcel</span>
          <span class="text-mute">{version}</span>
        </div>
      </div>
    </Panel>
  );
}

