// Parcel dashboard. No framework, no build step: tiny DOM helpers and a
// History API router. All data is rendered with textContent (never
// innerHTML), since the API token lives in localStorage.

const TOKEN_KEY = "parcel.token";
const app = document.getElementById("app");
const nav = document.getElementById("nav");

// ---------- DOM helpers ----------

function h(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (k === "href") el.setAttribute("href", safeHref(v));
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

function safeHref(v) {
  const s = String(v);
  if (s.startsWith("/") && !s.startsWith("//")) return s;
  try {
    const u = new URL(s);
    if (u.protocol === "http:" || u.protocol === "https:") return u.href;
  } catch {}
  return "#";
}

const link = (to, ...children) => h("a", { href: to, "data-link": true }, ...children);
const ext = (url, text) => h("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, text || url.replace(/^https?:\/\//, ""));

function mount(...nodes) {
  app.replaceChildren(...nodes);
}

let toastTimer;
function toast(msg, bad = false) {
  const t = document.getElementById("toast");
  t.textContent = msg;
  t.className = "show" + (bad ? " bad" : "");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.className = ""), bad ? 6000 : 2500);
}

function ago(ts) {
  if (!ts) return "";
  const s = (Date.now() - Date.parse(ts)) / 1000;
  if (s < 60) return `${Math.max(0, Math.floor(s))}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 172800) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

const short = (sha) => (sha ? sha.slice(0, 7) : "");
const status = (s) => h("span", { class: "status " + s }, s);

// ---------- API ----------

class APIError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

async function api(method, path, body) {
  const headers = { Authorization: "Bearer " + localStorage.getItem(TOKEN_KEY) };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch("/api/v1" + path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 401) {
    localStorage.removeItem(TOKEN_KEY);
    go("/login");
    throw new APIError(401, "signed out");
  }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new APIError(res.status, data.error || res.statusText);
  return data;
}

// streamEvents reads an SSE response with fetch (EventSource can't send
// an Authorization header) and calls onEvent(event, data).
async function streamEvents(path, signal, onEvent) {
  const res = await fetch("/api/v1" + path, {
    headers: { Authorization: "Bearer " + localStorage.getItem(TOKEN_KEY) },
    signal,
  });
  if (!res.ok) throw new APIError(res.status, (await res.json().catch(() => ({}))).error || res.statusText);
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buf += value;
    let i;
    while ((i = buf.indexOf("\n\n")) >= 0) {
      const chunk = buf.slice(0, i);
      buf = buf.slice(i + 2);
      let event = "message";
      const data = [];
      for (const line of chunk.split("\n")) {
        if (line.startsWith("event: ")) event = line.slice(7);
        else if (line.startsWith("data: ")) data.push(line.slice(6));
        else if (line === "data:") data.push("");
      }
      onEvent(event, data.join("\n"));
    }
  }
}

// ---------- router ----------

let pageAbort = new AbortController();
const routes = [
  [/^\/login$/, loginPage],
  [/^\/$/, projectsPage],
  [/^\/projects\/([^/]+)(?:\/([a-z]+))?$/, projectPage],
  [/^\/deployments\/([^/]+)$/, deploymentPage],
];

function go(path, replace = false) {
  if (replace) history.replaceState(null, "", path);
  else history.pushState(null, "", path);
  render();
}

async function render() {
  pageAbort.abort();
  pageAbort = new AbortController();
  const path = location.pathname;
  if (!localStorage.getItem(TOKEN_KEY) && path !== "/login") return go("/login", true);
  renderNav();
  for (const [re, page] of routes) {
    const m = path.match(re);
    if (m) {
      try {
        await page(pageAbort.signal, ...m.slice(1).map((x) => x && decodeURIComponent(x)));
      } catch (e) {
        if (e.name === "AbortError" || e.status === 401) return;
        mount(h("div", { class: "panel empty err" }, e.message));
      }
      return;
    }
  }
  mount(h("div", { class: "panel empty" }, "Page not found. ", link("/", "Back to projects")));
}

document.addEventListener("click", (e) => {
  const a = e.target.closest("a[data-link]");
  if (!a || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  e.preventDefault();
  go(a.getAttribute("href"));
});
addEventListener("popstate", render);

function renderNav() {
  nav.replaceChildren();
  if (!localStorage.getItem(TOKEN_KEY) || location.pathname === "/login") return;
  nav.append(
    link("/", "Projects"),
    h("button", {
      class: "link",
      onclick: () => {
        localStorage.removeItem(TOKEN_KEY);
        go("/login");
      },
    }, "Sign out"),
  );
}

// ---------- pages ----------

function loginPage() {
  document.title = "Sign in · Parcel";
  const input = h("input", { type: "password", placeholder: "API token", autocomplete: "current-password", required: true });
  const err = h("div", { class: "err" });
  mount(
    h("div", { class: "login panel pad" },
      h("h1", {}, "Sign in"),
      h("p", { class: "sub" }, "Paste an API token. Create one on the server with:"),
      h("pre", { class: "log" }, "sudo -u parcel parceld token create \\\n  --email you@example.com --name browser"),
      h("form", {
        onsubmit: async (e) => {
          e.preventDefault();
          localStorage.setItem(TOKEN_KEY, input.value.trim());
          try {
            const me = await fetch("/api/v1/whoami", { headers: { Authorization: "Bearer " + input.value.trim() } });
            if (!me.ok) throw new Error("That token wasn't accepted.");
            go("/", true);
          } catch (ex) {
            localStorage.removeItem(TOKEN_KEY);
            err.textContent = ex.message;
          }
        },
      }, input, h("button", { class: "primary", type: "submit" }, "Sign in"), err),
    ),
  );
  input.focus();
}

async function projectsPage(signal) {
  document.title = "Projects · Parcel";
  const projects = await api("GET", "/projects");
  const latest = await Promise.all(
    projects.map((p) => api("GET", `/projects/${encodeURIComponent(p.name)}/deployments?limit=10`).catch(() => [])),
  );
  if (signal.aborted) return;
  const cards = projects.map((p, i) => {
    const deps = latest[i];
    const live = deps.find((d) => d.status === "ready" && d.environment === "production");
    const last = deps.find((d) => d.environment === "production") || deps[0];
    return link(`/projects/${encodeURIComponent(p.name)}`,
      h("div", { class: "name" }, p.name),
      h("div", { class: "sub mono" }, live ? live.url.replace(/^https?:\/\//, "") : "not deployed"),
      h("div", { class: "meta" },
        last ? status(last.status) : null,
        last ? h("span", {}, ago(last.created_at)) : null,
        h("span", {}, p.build_type),
        p.repo_url ? h("span", {}, `${p.repo_url}@${p.prod_branch}`) : null,
      ),
    );
  });
  cards.forEach((c) => c.classList.add("panel", "card"));
  mount(
    h("div", { class: "head" }, h("div", {}, h("h1", {}, "Projects"), h("div", { class: "sub" }, `${projects.length} on this server`))),
    projects.length
      ? h("div", { class: "grid" }, cards)
      : h("div", { class: "panel empty" },
          "No projects yet. From an app's directory run ", h("code", {}, "parcel deploy"), "."),
  );
}

const TABS = [
  ["deployments", "Deployments"],
  ["previews", "Previews"],
  ["domains", "Domains"],
  ["env", "Environment"],
  ["settings", "Settings"],
];

async function projectPage(signal, name, tab = "deployments") {
  document.title = `${name} · Parcel`;
  const base = `/projects/${encodeURIComponent(name)}`;
  const [project, deps] = await Promise.all([api("GET", base), api("GET", `${base}/deployments?limit=50`)]);
  if (signal.aborted) return;
  const live = deps.find((d) => d.status === "ready" && d.environment === "production");
  const body = h("div");
  mount(
    h("div", { class: "crumbs" }, link("/", "Projects"), " / ", name),
    h("div", { class: "head" },
      h("div", {}, h("h1", {}, project.name),
        h("div", { class: "sub" }, live ? ext(live.url) : "No live production deployment")),
      project.repo_url ? h("span", { class: "pill" }, `github.com/${project.repo_url} · ${project.prod_branch}`) : null,
    ),
    h("nav", { class: "tabs" },
      TABS.map(([id, label]) => {
        const a = link(`${base}${id === "deployments" ? "" : "/" + id}`, label);
        if (id === tab) a.classList.add("on");
        return a;
      }),
    ),
    body,
  );
  const views = { deployments: deploymentsTab, previews: previewsTab, domains: domainsTab, env: envTab, settings: settingsTab };
  const view = views[tab];
  if (!view) return body.append(h("div", { class: "panel empty" }, "Unknown tab."));
  await view(body, project, deps, signal);

  // Keep the timeline fresh while something is in flight.
  if (tab === "deployments" && deps.some((d) => ["queued", "building", "deploying"].includes(d.status))) {
    setTimeout(() => !signal.aborted && render(), 3000);
  }
}

function deploymentsTab(body, project, deps) {
  if (!deps.length) {
    body.append(h("div", { class: "panel empty" }, "No deployments yet."));
    return;
  }
  const rows = deps.map((d) => {
    const canRollback = d.status === "superseded" && !d.artifact_removed;
    const tr = h("tr", { class: "click", onclick: (e) => !e.target.closest("button,a") && go(`/deployments/${d.id}`) },
      h("td", {}, status(d.status)),
      h("td", {}, d.preview_key ? h("span", { class: "pill" }, d.preview_key) : "production"),
      h("td", { class: "mono" }, d.id),
      h("td", { class: "hide-sm" }, describeSource(d)),
      h("td", { class: "hide-sm sub" }, ago(d.created_at)),
      h("td", { class: "actions" },
        d.status === "ready" && d.url ? ext(d.url, "Visit") : null,
        canRollback
          ? h("button", {
              onclick: async (e) => {
                const b = e.target;
                if (!confirm(`Make ${d.id} live again${d.preview_key ? ` for preview ${d.preview_key}` : ""}?`)) return;
                b.disabled = true;
                try {
                  const nd = await api("POST", `/deployments/${d.id}/rollback`);
                  toast("Rollback queued");
                  go(`/deployments/${nd.id}`);
                } catch (ex) {
                  toast(ex.message, true);
                  b.disabled = false;
                }
              },
            }, "Roll back")
          : null,
      ),
    );
    return tr;
  });
  body.append(
    h("div", { class: "panel" },
      h("table", {},
        h("thead", {}, h("tr", {}, h("th", {}, "Status"), h("th", {}, "Environment"), h("th", {}, "Deployment"),
          h("th", { class: "hide-sm" }, "Source"), h("th", { class: "hide-sm" }, "Created"), h("th"))),
        h("tbody", {}, rows),
      ),
    ),
  );
}

function describeSource(d) {
  if (d.rollback_of) return h("span", { class: "sub" }, "rollback of ", h("span", { class: "mono" }, d.rollback_of));
  const bits = [];
  if (d.git_ref) bits.push(d.git_ref);
  if (d.git_sha) bits.push(h("span", { class: "mono" }, short(d.git_sha)));
  if (d.pr_number) bits.push(`PR #${d.pr_number}`);
  if (!bits.length) bits.push(d.source_kind === "image" ? "image" : "CLI upload");
  return h("span", {}, bits.map((b, i) => [i ? " · " : "", b]));
}

async function previewsTab(body, project) {
  const previews = await api("GET", `/projects/${encodeURIComponent(project.name)}/previews`);
  if (!previews.length) {
    body.append(h("div", { class: "panel empty" },
      "No previews. Open a pull request on a connected repo, or run ", h("code", {}, "parcel deploy --branch"), "."));
    return;
  }
  body.append(
    h("div", { class: "panel" },
      h("table", {},
        h("thead", {}, h("tr", {}, h("th", {}, "Preview"), h("th", {}, "Latest"), h("th", {}, "URL"), h("th"))),
        h("tbody", {}, previews.map((p) =>
          h("tr", {},
            h("td", {}, p.key, p.pr_number ? h("span", { class: "sub" }, ` · PR #${p.pr_number}`) : null),
            h("td", {}, link(`/deployments/${p.latest.id}`, status(p.latest.status))),
            h("td", {}, p.live ? ext(p.url) : h("span", { class: "sub" }, "not live yet")),
            h("td", { class: "actions" },
              h("button", {
                class: "danger",
                onclick: async () => {
                  if (!confirm(`Take preview ${p.key} down?`)) return;
                  try {
                    await api("DELETE", `/projects/${encodeURIComponent(project.name)}/previews/${encodeURIComponent(p.key)}`);
                    toast(`Preview ${p.key} is down`);
                    render();
                  } catch (ex) {
                    toast(ex.message, true);
                  }
                },
              }, "Take down"),
            ),
          ),
        )),
      ),
    ),
  );
}

async function domainsTab(body, project) {
  const base = `/projects/${encodeURIComponent(project.name)}/domains`;
  const domains = await api("GET", base);
  const input = h("input", { placeholder: "www.example.com", required: true, size: 32 });
  const act = (fn, msg) => async (e) => {
    e.target.disabled = true;
    try {
      const res = await fn();
      if (msg) toast(typeof msg === "function" ? msg(res) : msg, typeof msg === "function" && !res?.verified);
      render();
    } catch (ex) {
      toast(ex.message, true);
      e.target.disabled = false;
    }
  };
  body.append(
    h("form", {
      class: "row panel pad",
      onsubmit: async (e) => {
        e.preventDefault();
        try {
          const d = await api("POST", base, { hostname: input.value });
          toast(d.verified ? `${d.hostname} is live` : `Added ${d.hostname}; set up DNS below`);
          render();
        } catch (ex) {
          toast(ex.message, true);
        }
      },
    }, input, h("button", { class: "primary", type: "submit" }, "Add domain")),
    ...(domains.length
      ? domains.map((d) =>
          h("div", { class: "panel pad", style: null },
            h("div", { class: "head" },
              h("div", {},
                h("strong", {}, d.verified ? ext("https://" + d.hostname, d.hostname) : d.hostname), " ",
                d.verified ? h("span", { class: "pill live" }, "verified") : h("span", { class: "pill" }, "pending DNS"),
                !d.verified && d.last_error ? h("div", { class: "sub" }, d.last_error) : null),
              h("div", {},
                d.verified ? null : h("button", {
                  onclick: act(() => api("POST", `${base}/${encodeURIComponent(d.hostname)}/verify`),
                    (r) => (r.verified ? `${r.hostname} verified` : "Not verified yet")),
                }, "Check now"), " ",
                h("button", {
                  class: "danger",
                  onclick: (e) => confirm(`Remove ${d.hostname}?`) &&
                    act(() => api("DELETE", `${base}/${encodeURIComponent(d.hostname)}`), "Removed")(e),
                }, "Remove")),
            ),
            d.verified ? null : h("table", {},
              h("thead", {}, h("tr", {}, h("th", {}, "Type"), h("th", {}, "Name"), h("th", {}, "Value"))),
              h("tbody", {}, d.dns.map((r) => h("tr", {}, h("td", {}, r.type), h("td", { class: "mono" }, r.name), h("td", { class: "mono" }, r.value))))),
          ))
      : [h("div", { class: "hint" }, "Custom domains serve the production deployment once their DNS points here. Certificates are issued automatically.")]),
  );
  body.querySelectorAll(".panel.pad").forEach((el, i) => i && (el.style.marginTop = "12px"));
}

async function envTab(body, project) {
  const base = `/projects/${encodeURIComponent(project.name)}/env`;
  for (const scope of ["production", "preview"]) {
    const vars = await api("GET", `${base}?scope=${scope}`);
    const key = h("input", { placeholder: "KEY", required: true, pattern: "[A-Za-z_][A-Za-z0-9_]*", size: 18 });
    const val = h("input", { placeholder: "value", size: 28 });
    body.append(
      h("h2", {}, scope === "production" ? "Production" : "Previews"),
      h("div", { class: "panel" },
        h("table", {},
          h("tbody", {},
            vars.map((v) => {
              const shown = h("span", { class: "mono" }, "••••••••");
              return h("tr", {},
                h("td", { class: "mono" }, v.key),
                h("td", {}, shown),
                h("td", { class: "actions" },
                  h("button", { class: "link", onclick: (e) => {
                    const hidden = shown.textContent === "••••••••";
                    shown.textContent = hidden ? v.value : "••••••••";
                    e.target.textContent = hidden ? "Hide" : "Reveal";
                  } }, "Reveal"), "  ",
                  h("button", {
                    class: "danger",
                    onclick: async () => {
                      if (!confirm(`Delete ${v.key} (${scope})?`)) return;
                      try {
                        await api("DELETE", `${base}/${encodeURIComponent(v.key)}?scope=${scope}`);
                        toast(`Deleted ${v.key}. Redeploy to apply.`);
                        render();
                      } catch (ex) {
                        toast(ex.message, true);
                      }
                    },
                  }, "Delete")),
              );
            }),
            h("tr", {}, h("td", { colspan: 3 },
              h("form", {
                class: "row",
                onsubmit: async (e) => {
                  e.preventDefault();
                  try {
                    await api("PUT", `${base}/${encodeURIComponent(key.value)}?scope=${scope}`, { value: val.value });
                    toast(`Saved ${key.value}. Redeploy to apply.`);
                    render();
                  } catch (ex) {
                    toast(ex.message, true);
                  }
                },
              }, key, val, h("button", { type: "submit" }, "Save")))),
          ),
        ),
      ),
    );
  }
  body.append(h("div", { class: "hint" }, "Values are encrypted at rest. Changes apply to the next deployment."));
}

function settingsTab(body, project) {
  const field = (label, input, hint) => h("label", { class: "field" }, label, input, hint ? h("span", {}, hint) : null);
  const inp = (name, value, attrs = {}) => h("input", { name, value: value ?? "", ...attrs });
  const buildType = h("select", { name: "build_type" },
    ["auto", "dockerfile", "image", "static"].map((t) => h("option", { value: t, selected: project.build_type === t }, t)));
  const form = h("form", {
    class: "panel pad",
    onsubmit: async (e) => {
      e.preventDefault();
      const f = new FormData(form);
      const body = {
        build_type: f.get("build_type"),
        image: f.get("image"),
        port: Number(f.get("port")),
        root_dir: f.get("root_dir"),
        build_command: f.get("build_command"),
        output_dir: f.get("output_dir"),
        repo: f.get("repo"),
        prod_branch: f.get("prod_branch"),
      };
      try {
        await api("PATCH", `/projects/${encodeURIComponent(project.name)}`, body);
        toast("Saved. Applies to the next deployment.");
      } catch (ex) {
        toast(ex.message, true);
      }
    },
  },
    h("div", { class: "fields" },
      field("Build type", buildType, "auto: Dockerfile if present, else Railpack"),
      field("Port", inp("port", project.port, { type: "number", min: 1, max: 65535 }), "The port your app listens on"),
      field("Image", inp("image", project.image, { placeholder: "nginx:alpine" }), "For build type image"),
      field("Root directory", inp("root_dir", project.root_dir, { placeholder: "." }), "App folder inside the source"),
      field("Build command", inp("build_command", project.build_command, { placeholder: "npm run build" }), "Static sites"),
      field("Output directory", inp("output_dir", project.output_dir, { placeholder: "auto-detect" }), "Static sites"),
      field("GitHub repository", inp("repo", project.repo_url, { placeholder: "owner/repo" }), "Requires the Parcel GitHub App"),
      field("Production branch", inp("prod_branch", project.prod_branch, { required: true })),
    ),
    h("div", { style: null, class: "row" }, h("button", { class: "primary", type: "submit" }, "Save settings")),
  );
  form.lastChild.style.marginTop = "16px";
  body.append(form);
}

async function deploymentPage(signal, id) {
  document.title = `${id} · Parcel`;
  let d = await api("GET", `/deployments/${encodeURIComponent(id)}`);
  const projects = await api("GET", "/projects");
  if (signal.aborted) return;
  const project = projects.find((p) => p.id === d.project_id);
  const pname = project ? project.name : d.project_id;

  const statusSlot = h("dd");
  const urlSlot = h("dd");
  const errSlot = h("div", { class: "err" });
  const log = h("pre", { class: "log" });
  const paint = () => {
    statusSlot.replaceChildren(status(d.status));
    urlSlot.replaceChildren(d.url && d.status === "ready" ? ext(d.url) : h("span", { class: "sub" }, d.url || "—"));
    errSlot.textContent = d.error ? d.error : "";
  };
  mount(
    h("div", { class: "crumbs" }, link("/", "Projects"), " / ", link(`/projects/${encodeURIComponent(pname)}`, pname), " / ", id),
    h("div", { class: "head" }, h("h1", { class: "mono" }, id)),
    h("div", { class: "panel pad" },
      h("dl", { class: "kv" },
        h("dt", {}, "Status"), statusSlot,
        h("dt", {}, "URL"), urlSlot,
        h("dt", {}, "Environment"), h("dd", {}, d.preview_key ? `preview · ${d.preview_key}` : "production"),
        h("dt", {}, "Source"), h("dd", {}, describeSource(d)),
        d.build_strategy ? [h("dt", {}, "Build"), h("dd", {}, d.build_strategy)] : null,
        h("dt", {}, "Created"), h("dd", {}, new Date(d.created_at).toLocaleString()),
      ),
      errSlot,
    ),
    h("h2", {}, "Build log"),
    log,
  );
  paint();

  let stick = true;
  log.addEventListener("scroll", () => (stick = log.scrollTop + log.clientHeight >= log.scrollHeight - 30));
  try {
    await streamEvents(`/deployments/${encodeURIComponent(id)}/events`, signal, (event, data) => {
      if (event === "log") {
        log.append(data + "\n");
        if (stick) log.scrollTop = log.scrollHeight;
        if (d.status === "queued") {
          d.status = "building";
          paint();
        }
      } else if (event === "status") {
        d = JSON.parse(data);
        paint();
      }
    });
  } catch (e) {
    if (e.name !== "AbortError") log.append(`\n[log stream ended: ${e.message}]\n`);
  }
  if (!log.textContent) log.textContent = "(no build output)";
}

render();
