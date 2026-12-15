// Entry point: the router and the shell (magenta rail, top bar).
import type { ComponentChildren } from "preact";
import { render } from "preact";
import { useEffect, useState } from "preact/hooks";
import { api, appPath, dbPath, navigate, path, signOut, token, whoami, type Me } from "./lib";
import { useStore } from "./store";
import { LinkButton, Toasts, cx } from "./ui";
import { Overview } from "./screens/overview";
import { AppsList, AppDetail } from "./screens/apps";
import { NewApp } from "./screens/newapp";
import { DeploymentPage } from "./screens/deployment";
import { DatabasesList, DatabaseDetail } from "./screens/databases";
import { ServerPage } from "./screens/server";
import { PeoplePage } from "./screens/people";
import { Login } from "./screens/login";

type Route = { section: string; title: string; view: () => ComponentChildren };

function route(p: string, me: Me): Route | null {
  const m = (re: RegExp) => p.match(re)?.slice(1).map((x) => x && decodeURIComponent(x));
  let a;
  if (p === "/") return { section: "overview", title: "Overview", view: () => <Overview /> };
  if (p === "/apps") return { section: "apps", title: "Apps", view: () => <AppsList /> };
  if (p === "/new") return { section: "apps", title: "New project", view: () => <NewApp /> };
  if ((a = m(/^\/apps\/([^/]+)(?:\/([a-z]+))?\/?$/))) {
    const [name, tab] = a;
    return { section: "apps", title: name!, view: () => <AppDetail key={name} name={name!} tab={tab || "deployments"} /> };
  }
  if ((a = m(/^\/deployments\/([^/]+)\/?$/))) return { section: "apps", title: "Deployment", view: () => <DeploymentPage key={a![0]} id={a![0]!} /> };
  if (p === "/databases") return { section: "databases", title: "Databases", view: () => <DatabasesList /> };
  if ((a = m(/^\/databases\/([^/]+)\/?$/))) return { section: "databases", title: a[0]!, view: () => <DatabaseDetail key={a![0]} name={a![0]!} me={me} /> };
  if (p === "/server") return { section: "server", title: "Server", view: () => <ServerPage me={me} /> };
  if (p === "/people") return { section: "people", title: me.role === "owner" ? "People and access" : "Access", view: () => <PeoplePage me={me} /> };
  return null;
}

function App() {
  const p = useStore(path);
  const [me, setMe] = useState<Me | null>(null);

  // Old dashboard links (/projects/…) still work.
  useEffect(() => {
    if (p.startsWith("/projects/")) navigate(p.replace(/^\/projects\//, "/apps/").replace(/\/metrics$/, "/usage"), true);
  }, [p]);

  useEffect(() => {
    if (p === "/login") return;
    if (!token()) return navigate("/login", true);
    whoami().then(setMe, () => {});
  }, [p === "/login"]);

  if (p === "/login") return <Login />;
  if (!token() || !me) return <div class="min-h-dvh bg-ground" aria-busy="true" />;

  const r = route(p, me);
  document.title = r ? `${r.title} · Parcel` : "Not found · Parcel";
  return (
    <Shell me={me} section={r?.section ?? ""} title={r?.title ?? "Not found"}>
      {r ? (
        r.view()
      ) : (
        <p class="text-mute">
          There's nothing at this address. <a href="/" class="text-info underline">Go to the overview</a>.
        </p>
      )}
    </Shell>
  );
}

const NAV: [string, string, string][] = [
  ["overview", "Overview", "/"],
  ["apps", "Apps", "/apps"],
  ["databases", "Databases", "/databases"],
  ["server", "Server", "/server"],
  ["people", "People", "/people"],
];

function Shell({ me, section, title, children }: { me: Me; section: string; title: string; children: ComponentChildren }) {
  const nav = NAV.map(([id, label, href]) => [id, id === "people" && me.role !== "owner" ? "Access" : label, href]);
  return (
    <div class="min-h-dvh lg:grid lg:grid-cols-[232px_minmax(0,1fr)]">
      <nav aria-label="Main" class="flex flex-wrap items-center gap-1 bg-mag px-3 py-2 text-white lg:flex-nowrap lg:sticky lg:top-0 lg:h-dvh lg:flex-col lg:items-stretch lg:px-4 lg:py-5.5">
        <a href="/" class="mr-3 flex shrink-0 items-center gap-2.5 px-2 text-lg font-bold text-white no-underline lg:mr-0 lg:px-2.5 lg:pb-5.5 lg:text-[1.1875rem]">
          <Logo />
          Parcel
        </a>
        <div class="order-last flex basis-full flex-wrap gap-0.5 lg:order-none lg:basis-auto lg:flex-col lg:gap-1">
        {nav.map(([id, label, href]) => (
          <a
            href={href}
            aria-current={id === section ? "page" : undefined}
            class={cx(
              "shrink-0 rounded-[7px] px-2.5 py-1.5 font-semibold lg:px-3 no-underline transition-colors duration-150 lg:py-[9px]",
              id === section ? "bg-white text-mag-deep" : "text-rail-ink hover:bg-white/12 hover:text-white",
            )}
          >
            {label}
          </a>
        ))}
        </div>
        <div class="ml-auto shrink-0 px-3 text-xs text-rail-ink lg:ml-0 lg:mt-auto">
          <span class="hidden lg:block">
            Signed in as <span class="block truncate font-semibold text-white" title={me.email}>{me.email}</span>{me.role === "owner" ? "Owner" : "Member"}
          </span>
          <button type="button" onClick={signOut} class="font-semibold lg:mt-1 text-white underline decoration-white/50 underline-offset-2 hover:decoration-white">
            Sign out
          </button>
        </div>
      </nav>
      <div class="min-w-0">
        <header class="flex flex-wrap items-center gap-3.5 border-b border-line px-5 py-4 lg:px-8 lg:py-[18px]">
          <h1 class="mr-auto min-w-0 truncate text-2xl font-bold">{title}</h1>
          <Finder />
          <LinkButton href="/new" kind="primary">
            New project
          </LinkButton>
        </header>
        <main id="app-main" class="px-5 py-6 lg:px-8">
          {children}
        </main>
      </div>
      <Toasts />
    </div>
  );
}

// Finder jumps to an app or database by name.
function Finder() {
  const [opts, setOpts] = useState<[string, string][]>([]);
  const [q, setQ] = useState("");
  const load = () => {
    if (opts.length) return;
    Promise.all([api<{ name: string }[]>("GET", "/projects"), api<{ name: string }[]>("GET", "/services")])
      .then(([ps, ss]) =>
        setOpts([
          ...ps.map((p) => [`${p.name}`, appPath(p.name)] as [string, string]),
          ...ss.map((s) => [`${s.name} (database)`, dbPath(s.name)] as [string, string]),
          ["Server settings", "/server"],
          ["People and tokens", "/people"],
          ["New project", "/new"],
        ]),
      )
      .catch(() => {});
  };
  const go = (v: string) => {
    const hit = opts.find(([label]) => label.toLowerCase() === v.trim().toLowerCase());
    if (hit) {
      navigate(hit[1]);
      setQ("");
      (document.activeElement as HTMLElement | null)?.blur();
    }
  };
  return (
    <form
      role="search"
      class="w-full sm:w-auto"
      onSubmit={(e) => {
        e.preventDefault();
        const hit = opts.find(([label]) => label.toLowerCase().includes(q.trim().toLowerCase()));
        if (hit && q.trim()) go(hit[0]);
      }}
    >
      <label class="sr-only" for="finder">
        Find an app, database or setting
      </label>
      <input
        id="finder"
        list="finder-options"
        type="search"
        value={q}
        onFocus={load}
        onInput={(e) => {
          setQ(e.currentTarget.value);
          go(e.currentTarget.value);
        }}
        placeholder="Find an app, database or setting"
        autocomplete="off"
        class="field-input w-full sm:w-[22.5rem]"
      />
      <datalist id="finder-options">
        {opts.map(([label]) => (
          <option value={label} />
        ))}
      </datalist>
    </form>
  );
}

const Logo = () => (
  <svg width="26" height="26" viewBox="0 0 26 26" fill="none" aria-hidden="true">
    <rect x="2" y="6" width="22" height="17" rx="3" stroke="currentColor" stroke-width="2" />
    <path d="M2 11h22M13 6v17" stroke="currentColor" stroke-width="2" />
  </svg>
);

export function start(el: HTMLElement) {
  render(<App />, el);
}
