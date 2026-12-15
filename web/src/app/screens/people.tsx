import { useState } from "preact/hooks";
import { ago, api, toast, type Me } from "../lib";
import { Button, CopyButton, Empty, ErrorBox, Field, Hint, Input, Panel, SectionTitle, Select, Skeleton, Table, confirmAction, useLoad } from "../ui";

type User = { id: string; email: string; role: "owner" | "member"; last_used_at?: string };
type Token = { id: string; name: string; created_at: string; last_used_at?: string; current: boolean };
type Audit = { id: number; at: string; actor: string; action: string; target?: string; status?: number };

export function PeoplePage({ me }: { me: Me }) {
  const owner = me.role === "owner";
  return (
    <div class="grid max-w-5xl gap-10">
      {owner && <People me={me} />}
      <Tokens />
      {owner && <AuditLog />}
    </div>
  );
}

// Secret shows a just-created token once, with a copy button.
function Secret({ intro, text, after }: { intro: string; text: string; after?: string }) {
  return (
    <div class="mt-4 rounded-lg border-2 border-mag bg-mag-wash px-5 py-4" role="status">
      <p class="font-semibold">{intro}</p>
      <div class="mt-2 flex flex-wrap items-center gap-3">
        <pre class="min-w-0 flex-1 overflow-x-auto rounded-md bg-log px-3 py-2 font-mono text-sm text-log-ink">{text}</pre>
        <CopyButton text={text} />
      </div>
      {after && <p class="mt-2 text-sm text-ink-2">{after}</p>}
    </div>
  );
}

function People({ me }: { me: Me }) {
  const { data, error, reload } = useLoad(() => api<User[]>("GET", "/users"), []);
  const [email, setEmail] = useState("");
  const [role, setRole] = useState("member");
  const [created, setCreated] = useState<{ email: string; token: string } | null>(null);
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={2} />;
  return (
    <section>
      <SectionTitle>People</SectionTitle>
      <Table head={["Person", "Role", "Last active", ""]}>
        {data.map((u) => (
          <tr>
            <td>
              {u.email}
              {u.id === me.id && <span class="text-mute"> (you)</span>}
            </td>
            <td>
              {u.id === me.id ? (
                u.role === "owner" ? "Owner" : "Member"
              ) : (
                <Select
                  aria-label={`Role of ${u.email}`}
                  value={u.role}
                  onChange={async (e) => {
                    const r = e.currentTarget.value;
                    try {
                      await api("PATCH", `/users/${encodeURIComponent(u.email)}`, { role: r });
                      toast(`${u.email} is now ${r === "owner" ? "an owner" : "a member"}`);
                    } catch (ex) {
                      toast((ex as Error).message, true);
                    }
                    reload();
                  }}
                >
                  <option value="member">Member</option>
                  <option value="owner">Owner</option>
                </Select>
              )}
            </td>
            <td class="text-mute">{u.last_used_at ? ago(u.last_used_at) : "Never"}</td>
            <td class="text-right">
              {u.id !== me.id && (
                <Button
                  kind="quiet"
                  class="text-fail-ink"
                  onClick={async () => {
                    if (!(await confirmAction({ title: `Remove ${u.email}?`, body: <p>Their access tokens stop working at once.</p>, confirm: "Remove", danger: true }))) return;
                    await api("DELETE", `/users/${encodeURIComponent(u.email)}`);
                    toast(`Removed ${u.email}`);
                    reload();
                  }}
                >
                  Remove
                </Button>
              )}
            </td>
          </tr>
        ))}
      </Table>
      <form
        class="mt-3 flex flex-wrap items-end gap-3 rounded-lg bg-sheet px-4 py-3"
        onSubmit={async (e) => {
          e.preventDefault();
          try {
            const r = await api<{ user: User; token: string }>("POST", "/users", { email, role });
            setCreated({ email: r.user.email, token: r.token });
            setEmail("");
            reload();
          } catch (ex) {
            toast((ex as Error).message, true);
          }
        }}
      >
        <Field label="Add a person" class="min-w-[16rem] flex-1">
          <Input type="email" value={email} onInput={(e) => setEmail(e.currentTarget.value)} placeholder="name@example.com" required />
        </Field>
        <Field label="Role">
          <Select value={role} onChange={(e) => setRole(e.currentTarget.value)}>
            <option value="member">Member</option>
            <option value="owner">Owner</option>
          </Select>
        </Field>
        <Button type="submit">Add person</Button>
      </form>
      {created && (
        <Secret
          intro={`Added ${created.email}. Send them this sign-in command now; it won't be shown again.`}
          text={`parcel login --server ${location.origin} --token ${created.token}`}
          after="They can also paste the token (the part after --token) into this dashboard's sign-in page."
        />
      )}
      <Hint>Members deploy and manage apps and databases. Owners can also manage people, alerts and upkeep, read the activity log, and delete databases.</Hint>
    </section>
  );
}

function Tokens() {
  const { data, error, reload } = useLoad(() => api<Token[]>("GET", "/tokens"), []);
  const [name, setName] = useState("");
  const [created, setCreated] = useState<{ name: string; token: string } | null>(null);
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={2} />;
  return (
    <section>
      <SectionTitle>Your access tokens</SectionTitle>
      <p class="mb-3 max-w-[70ch] text-sm text-ink-2">A token lets a browser, the command line or a script act as you. Revoke any you no longer use.</p>
      {data.length ? (
        <Table head={["Name", "Last used", "Created", ""]}>
          {data.map((t) => (
            <tr>
              <td class="font-semibold">
                {t.name}
                {t.current && <span class="font-normal text-mute"> (this browser)</span>}
              </td>
              <td class="text-mute">{t.last_used_at ? ago(t.last_used_at) : "Never"}</td>
              <td class="text-mute">{ago(t.created_at)}</td>
              <td class="text-right">
                {!t.current && (
                  <Button
                    kind="quiet"
                    class="text-fail-ink"
                    onClick={async () => {
                      if (!(await confirmAction({ title: `Revoke ${t.name}?`, body: <p>Anything using this token loses access at once.</p>, confirm: "Revoke", danger: true }))) return;
                      await api("DELETE", `/tokens/${t.id}`);
                      toast("Revoked");
                      reload();
                    }}
                  >
                    Revoke
                  </Button>
                )}
              </td>
            </tr>
          ))}
        </Table>
      ) : (
        <Empty title="No tokens" />
      )}
      <form
        class="mt-3 flex flex-wrap items-end gap-3 rounded-lg bg-sheet px-4 py-3"
        onSubmit={async (e) => {
          e.preventDefault();
          try {
            const r = await api<{ name: string; token: string }>("POST", "/tokens", { name });
            setCreated(r);
            setName("");
            reload();
          } catch (ex) {
            toast((ex as Error).message, true);
          }
        }}
      >
        <Field label="New token" class="min-w-[14rem] flex-1">
          <Input value={name} onInput={(e) => setName(e.currentTarget.value)} required autocomplete="off" placeholder="Where it will be used, e.g. laptop or ci" />
        </Field>
        <Button type="submit">Create token</Button>
      </form>
      {created && <Secret intro={`Token "${created.name}". Copy it now; it won't be shown again.`} text={created.token} />}
    </section>
  );
}

function AuditLog() {
  const { data, error, reload } = useLoad(() => api<Audit[]>("GET", "/audit?limit=50"), []);
  if (error) return <ErrorBox error={error} retry={reload} />;
  if (!data) return <Skeleton rows={3} />;
  return (
    <section>
      <SectionTitle>Activity log</SectionTitle>
      {data.length ? (
        <Table head={["When", "Who", "What", "On", "Result"]}>
          {data.map((e) => (
            <tr>
              <td class="whitespace-nowrap text-mute">{ago(e.at)}</td>
              <td>{e.actor}</td>
              <td class="font-mono text-xs">{e.action}</td>
              <td class="max-w-[14rem] truncate font-mono text-xs text-mute">{e.target || ""}</td>
              <td>{e.status && e.status >= 400 ? <span class="text-fail-ink">Refused ({e.status})</span> : "Done"}</td>
            </tr>
          ))}
        </Table>
      ) : (
        <Panel class="text-sm text-mute">Nothing recorded yet.</Panel>
      )}
      <Hint>Every change made through the dashboard, command line or API, with who made it. Kept for a year.</Hint>
    </section>
  );
}
