import { useState } from "preact/hooks";
import { ago, api, appPath, dbPath, fmt, plural, toast, type Me } from "../lib";
import { KINDS, type Alert, type Summary, type System } from "../model";
import { Usage } from "../charts";
import { Button, Capacity, Code, Empty, ErrorBox, Ext, Field, Hint, Input, Panel, SectionTitle, Select, Skeleton, Status, Table, confirmAction, useLoad } from "../ui";

export function ServerPage({ me }: { me: Me }) {
  const owner = me.role === "owner";
  const { data, error, reload } = useLoad(
    () => Promise.all([api<System>("GET", "/system"), api<Summary>("GET", "/metrics/summary"), api<Alert[]>("GET", "/alerts?limit=20")]),
    [],
    ([sys]) => (sys.pruning ? 3000 : 60000),
  );
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={4} />;
  const [sys, summary, alerts] = data;
  const up = sys.update;
  const t = sys.tunnel;
  const u = sys.usage;
  const running = [
    ...summary.projects.map((p) => ({ ...p, kind: "App", href: appPath(p.name, "usage") })),
    ...summary.services.map((d) => ({ ...d, kind: KINDS[d.kind] ?? d.kind, href: dbPath(d.name) })),
  ];

  return (
    <div class="grid max-w-6xl gap-8">
      {up?.available && up.latest && (
        <div class="flex flex-wrap items-center gap-3 rounded-lg border border-info px-5 py-3.5">
          <p class="min-w-0 flex-1">
            <b>Parcel {up.latest.version} is available.</b> To update, run <Code>sudo parceld update</Code> on the server.
          </p>
          <Ext href={up.latest.url}>What's new</Ext>
        </div>
      )}

      <section class="grid gap-4 lg:grid-cols-3">
        <Panel title="Machine">
          <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-sm">
            <dt class="text-mute">Parcel</dt>
            <dd>{sys.version}</dd>
            {sys.host && (
              <>
                <dt class="text-mute">Processor</dt>
                <dd>{plural(sys.host.NCPU, "core")}</dd>
                <dt class="text-mute">Memory</dt>
                <dd>{fmt.bytes(sys.host.MemTotal)}</dd>
                <dt class="text-mute">Docker</dt>
                <dd>{sys.host.ServerVersion}</dd>
              </>
            )}
            <dt class="text-mute">Updates</dt>
            <dd>
              {!up
                ? "–"
                : up.disabled
                  ? "Not checked on this build"
                  : up.available
                    ? `${up.latest!.version} available`
                    : up.error
                      ? `Couldn't check: ${up.error}`
                      : up.latest
                        ? "Up to date"
                        : "Checking…"}
            </dd>
          </dl>
        </Panel>
        <Panel title="Space">
          <div class="grid gap-3">
            {u?.disk_total ? <Capacity label="Storage" used={u.disk_used} total={u.disk_total} format={fmt.bytes} /> : null}
            {u?.mem_limit ? <Capacity label="Memory" used={u.mem_bytes} total={u.mem_limit} format={fmt.bytes} /> : null}
            {!u?.disk_total && !u?.mem_limit && <p class="text-sm text-mute">Not measured yet.</p>}
          </div>
        </Panel>
        <Panel title="Reaching the internet">
          {t ? (
            <div class="grid gap-1.5 text-sm">
              <Status form={t.state === "healthy" ? "live" : "fail"}>{t.state === "healthy" ? "Cloudflare Tunnel connected" : `Cloudflare Tunnel ${t.state}`}</Status>
              <p class="text-mute">{plural(t.connections, "connection")} to Cloudflare</p>
              {t.error && <p class="text-fail-ink">{t.error}</p>}
              {Object.entries(t.dns_errors || {}).map(([host, e]) => (
                <p class="text-fail-ink">
                  {host}: {e}
                </p>
              ))}
            </div>
          ) : (
            <p class="text-sm text-mute">Directly, through this machine's own address. A Cloudflare Tunnel can publish apps from behind a home router instead.</p>
          )}
        </Panel>
      </section>

      <section>
        <SectionTitle>Usage over time</SectionTitle>
        <Usage scope="host" cpus={sys.host?.NCPU} />
      </section>

      <section>
        <SectionTitle>Running now</SectionTitle>
        {running.length ? (
          <Table head={["Name", "Kind", "Processor", "Memory", "Network in / out", "Containers"]}>
            {running.map((x) => (
              <tr>
                <td>
                  <a href={x.href} class="font-semibold text-ink">
                    {x.name}
                  </a>
                </td>
                <td class="text-mute">{x.kind}</td>
                <td class="tabular-nums">{fmt.cores(x.sample.cpu)} cores</td>
                <td class="tabular-nums">
                  {fmt.bytes(x.sample.mem_bytes)}
                  {x.sample.mem_limit ? <span class="text-mute"> of {fmt.bytes(x.sample.mem_limit)}</span> : null}
                </td>
                <td class="tabular-nums">
                  {fmt.rate(x.sample.net_rx)} / {fmt.rate(x.sample.net_tx)}
                </td>
                <td class="tabular-nums">{x.sample.containers}</td>
              </tr>
            ))}
          </Table>
        ) : (
          <Empty title="Nothing is running" />
        )}
      </section>

      <section>
        <SectionTitle>Alerts</SectionTitle>
        {alerts.length ? (
          <ul class="divide-y divide-line rounded-lg border border-line">
            {alerts.map((a) => (
              <li class="grid gap-1 px-4 py-3 sm:grid-cols-[9rem_minmax(0,1fr)_auto] sm:gap-4">
                <Status form={a.level === "critical" ? "fail" : a.level === "warning" ? "move" : a.level === "resolved" ? "live" : "off"}>
                  {{ critical: "Problem", warning: "Warning", resolved: "Resolved", info: "Note" }[a.level]}
                </Status>
                <div class="min-w-0">
                  <p class="font-semibold">{a.title}</p>
                  {a.body && <p class="mt-0.5 whitespace-pre-wrap text-sm text-ink-2">{a.body}</p>}
                </div>
                <div class="text-sm text-mute sm:text-right">
                  {ago(a.at)}
                  <div class="text-xs">{a.delivered ? "Sent" : `Not sent: ${a.error}`}</div>
                </div>
              </li>
            ))}
          </ul>
        ) : (
          <Empty title="No alerts">Parcel alerts you when a live deploy fails, an app keeps crashing or runs out of memory, storage gets full, or a scheduled backup fails.</Empty>
        )}
        {owner && <Channels email={sys.email_alerts} />}
      </section>

      <section>
        <SectionTitle>Upkeep</SectionTitle>
        <Panel>
          <div class="flex flex-wrap items-center gap-4">
            <div class="min-w-0 flex-1 text-sm">
              <p>
                {sys.pruning
                  ? "Cleaning up now…"
                  : sys.upkeep
                    ? `Last cleaned up ${ago(sys.upkeep.finished_at)}, freeing ${fmt.bytes(sys.upkeep.bytes_reclaimed)}.`
                    : "Parcel cleans up daily: unused images, old build files and expired records."}
              </p>
              {(sys.upkeep?.orphan_volumes || []).map((v) => (
                <p class="text-move-ink">Storage volume {v} belongs to no database. Remove it on the server if you don't need it.</p>
              ))}
              <p class="mt-1 text-mute">
                Keeps usage history for {sys.retention.metrics}, alerts for {sys.retention.alerts}, and the activity log for {sys.retention.audit}.
              </p>
            </div>
            {owner && (
              <Button
                disabled={sys.pruning}
                busyText="Cleaning up…"
                onClick={async () => {
                  const r = await api<{ bytes_reclaimed: number }>("POST", "/system/prune");
                  toast(`Freed ${fmt.bytes(r.bytes_reclaimed)}`);
                  reload();
                }}
              >
                Clean up now
              </Button>
            )}
          </div>
        </Panel>
      </section>
    </div>
  );
}

type Channel = { name: string; kind: string; target: string };
const CHANNEL_KINDS: Record<string, string> = { discord: "Discord", slack: "Slack", webhook: "Webhook", email: "Email" };

function Channels({ email }: { email: boolean }) {
  const { data, error, reload } = useLoad(() => api<Channel[]>("GET", "/alerts/channels"), []);
  const [f, setF] = useState({ kind: "discord", target: "", name: "" });
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return null;
  return (
    <div class="mt-6">
      <h3 class="mb-3 font-bold">Where alerts are sent</h3>
      {data.length > 0 && (
        <Table>
          {data.map((c) => (
            <tr>
              <td class="font-semibold">{c.name}</td>
              <td class="text-mute">{CHANNEL_KINDS[c.kind] ?? c.kind}</td>
              <td class="max-w-[20rem] truncate font-mono text-xs text-mute">{c.target}</td>
              <td class="whitespace-nowrap text-right">
                <Button
                  kind="quiet"
                  busyText="Sending…"
                  onClick={async () => {
                    await api("POST", `/alerts/channels/${encodeURIComponent(c.name)}/test`);
                    toast("Test alert sent");
                  }}
                >
                  Send a test
                </Button>
                <Button
                  kind="quiet"
                  class="text-fail-ink"
                  onClick={async () => {
                    if (!(await confirmAction({ title: `Stop sending alerts to ${c.name}?`, confirm: "Remove", danger: true }))) return;
                    await api("DELETE", `/alerts/channels/${encodeURIComponent(c.name)}`);
                    toast("Removed");
                    reload();
                  }}
                >
                  Remove
                </Button>
              </td>
            </tr>
          ))}
        </Table>
      )}
      <form
        class="mt-3 flex flex-wrap items-end gap-3 rounded-lg bg-sheet px-4 py-3"
        onSubmit={async (e) => {
          e.preventDefault();
          try {
            await api("POST", "/alerts/channels", { kind: f.kind, target: f.target.trim(), name: f.name.trim() || f.kind });
            toast("Added. Send a test to check it works.");
            setF({ ...f, target: "", name: "" });
            reload();
          } catch (ex) {
            toast((ex as Error).message, true);
          }
        }}
      >
        <Field label="Send to">
          <Select value={f.kind} onChange={(e) => setF({ ...f, kind: e.currentTarget.value })}>
            {Object.entries(CHANNEL_KINDS)
              .filter(([k]) => email || k !== "email")
              .map(([k, l]) => (
                <option value={k}>{l}</option>
              ))}
          </Select>
        </Field>
        <Field label={f.kind === "email" ? "Email addresses" : "Webhook address"} class="min-w-[16rem] flex-1">
          <Input value={f.target} onInput={(e) => setF({ ...f, target: e.currentTarget.value })} required placeholder={f.kind === "email" ? "you@example.com, team@example.com" : "https://…"} autocomplete="off" />
        </Field>
        <Field label="Label (optional)" class="w-44">
          <Input value={f.name} onInput={(e) => setF({ ...f, name: e.currentTarget.value })} />
        </Field>
        <Button type="submit">Add</Button>
      </form>
      {!email && <Hint>Email alerts need PARCEL_SMTP_HOST and PARCEL_SMTP_FROM set on the server.</Hint>}
    </div>
  );
}
