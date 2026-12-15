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
  app.replaceChildren(...nodes.flat(Infinity).filter((n) => n != null && n !== false && n !== ""));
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
  [/^\/new$/, newProjectPage],
  [/^\/projects\/([^/]+)(?:\/([a-z]+))?$/, projectPage],
  [/^\/deployments\/([^/]+)$/, deploymentPage],
  [/^\/databases$/, databasesPage],
  [/^\/databases\/([^/]+)$/, databasePage],
  [/^\/server$/, serverPage],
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
    link("/databases", "Databases"),
    link("/server", "Server"),
    h("button", {
      class: "link",
      onclick: () => {
        localStorage.removeItem(TOKEN_KEY);
        mePromise = null;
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
        p.git_url ? h("span", {}, `${repoLabel(p.git_url)}@${p.prod_branch}`) : null,
      ),
    );
  });
  cards.forEach((c) => c.classList.add("panel", "card"));
  mount(
    h("div", { class: "head" },
      h("div", {}, h("h1", {}, "Projects"), h("div", { class: "sub" }, `${projects.length} on this server`)),
      h("a", { href: "/new", "data-link": true, class: "btn primary" }, "New project")),
    projects.length
      ? h("div", { class: "grid" }, cards)
      : h("div", { class: "panel empty" },
          link("/new", "Create a project"), " from a git repository or a Docker image, or run ",
          h("code", {}, "parcel deploy"), " in an app's directory."),
  );
}

// repoLabel shortens https://github.com/acme/site.git to github.com/acme/site.
const repoLabel = (u) => u.replace(/^https?:\/\//, "").replace(/\.git$/, "");

// nameFrom suggests a project name from a repository URL or image reference.
function nameFrom(src) {
  let base = src.trim().replace(/[?#].*$/, "").replace(/\/+$/, "").replace(/\.git$/, "");
  base = base.split("/").pop() || "";
  base = base.split("@")[0].split(":")[0];
  return base.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40).replace(/-+$/, "");
}

// parseEnv reads KEY=value lines, skipping blanks and # comments.
function parseEnv(text) {
  const vars = [];
  for (const [i, raw] of text.split("\n").entries()) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    const key = (eq < 0 ? line : line.slice(0, eq)).replace(/^export\s+/, "").trim();
    if (eq < 0 || !/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) throw new Error(`Environment line ${i + 1}: use KEY=value`);
    let value = line.slice(eq + 1).trim();
    if (value.length > 1 && value[0] === value.at(-1) && (value[0] === '"' || value[0] === "'")) value = value.slice(1, -1);
    vars.push([key, value]);
  }
  return vars;
}

function newProjectPage() {
  document.title = "New project · Parcel";
  let source = sessionStorage.getItem("parcel.newsource") || "git";
  let nameTouched = false;

  const field = (label, input, hint) => h("label", { class: "field" }, label, input, hint ? h("span", {}, hint) : null);
  const name = h("input", { name: "name", required: true, pattern: "[a-z0-9]([a-z0-9\\-]*[a-z0-9])?", maxlength: 40, placeholder: "my-app", autocomplete: "off" });
  const gitURL = h("input", { name: "git_url", type: "url", placeholder: "https://github.com/owner/repo", autocomplete: "off" });
  const branch = h("input", { name: "branch", value: "main", pattern: "[A-Za-z0-9._\\/\\-]+" });
  const rootDir = h("input", { name: "root_dir", placeholder: "." });
  const buildType = h("select", { name: "build_type" },
    h("option", { value: "auto" }, "Automatic (Dockerfile, else Railpack)"),
    h("option", { value: "dockerfile" }, "Dockerfile"),
    h("option", { value: "static" }, "Static site"));
  const buildCommand = h("input", { name: "build_command", placeholder: "npm run build" });
  const outputDir = h("input", { name: "output_dir", placeholder: "auto-detect" });
  const image = h("input", { name: "image", placeholder: "nginx:alpine or ghcr.io/owner/app:tag", autocomplete: "off" });
  const port = h("input", { name: "port", type: "number", min: 1, max: 65535, placeholder: "auto" });
  const envText = h("textarea", { name: "env", rows: 4, spellcheck: false, placeholder: "DATABASE_URL=postgres://…\nGREETING=hello" });
  const progress = h("div", { class: "sub" });
  const submit = h("button", { class: "primary", type: "submit" }, "Create and deploy");

  const srcInput = () => (source === "git" ? gitURL : image);
  for (const el of [gitURL, image]) {
    el.addEventListener("input", () => {
      if (!nameTouched) name.value = nameFrom(el.value);
    });
  }
  name.addEventListener("input", () => (nameTouched = name.value !== ""));

  const gitFields = h("div", { class: "fields" },
    field("Repository URL", gitURL, "A public repository on GitHub, GitLab, Codeberg, Gitea…"),
    field("Branch", branch, "Deployed to production"),
    field("Root directory", rootDir, "App folder inside the repository"),
    field("Build", buildType, "Railpack detects Node, Python, Go, PHP and more"),
  );
  const staticFields = h("div", { class: "fields" },
    field("Build command", buildCommand, "Optional; runs before the output is collected"),
    field("Output directory", outputDir, "e.g. dist, build or public"),
  );
  const imageFields = h("div", { class: "fields" },
    field("Image", image, "Pulled from Docker Hub or any public registry"),
  );
  const paintSource = () => {
    gitFields.hidden = source !== "git";
    staticFields.hidden = source !== "git" || buildType.value !== "static";
    imageFields.hidden = source !== "image";
    gitURL.required = source === "git";
    image.required = source === "image";
    port.closest("label").hidden = source === "git" && buildType.value === "static";
    picker.querySelectorAll("button").forEach((b) => b.classList.toggle("on", b.dataset.src === source));
  };
  buildType.addEventListener("change", paintSource);
  const picker = h("div", { class: "row rangepick", role: "group", "aria-label": "Deploy from" },
    [["git", "Git repository"], ["image", "Docker image"]].map(([id, label]) =>
      h("button", {
        type: "button", "data-src": id,
        onclick: () => {
          source = id;
          sessionStorage.setItem("parcel.newsource", id);
          if (!nameTouched) name.value = nameFrom(srcInput().value);
          paintSource();
          srcInput().focus();
        },
      }, label)));

  const form = h("form", {
    class: "panel pad stack",
    onsubmit: async (e) => {
      e.preventDefault();
      let vars;
      try {
        vars = parseEnv(envText.value);
      } catch (ex) {
        return toast(ex.message, true);
      }
      const body = { name: name.value.trim() };
      if (port.value) body.port = Number(port.value);
      if (source === "git") {
        Object.assign(body, { git_url: gitURL.value.trim(), prod_branch: branch.value.trim() || "main", build_type: buildType.value });
        if (rootDir.value.trim()) body.root_dir = rootDir.value.trim();
        if (buildType.value === "static") Object.assign(body, { build_command: buildCommand.value, output_dir: outputDir.value });
      } else {
        Object.assign(body, { build_type: "image", image: image.value.trim() });
      }
      submit.disabled = true;
      let created = false;
      const pbase = `/projects/${encodeURIComponent(body.name)}`;
      try {
        progress.textContent = "Creating project…";
        await api("POST", "/projects", body);
        created = true;
        for (const [i, [k, v]] of vars.entries()) {
          progress.textContent = `Saving environment variables (${i + 1}/${vars.length})…`;
          await api("PUT", `${pbase}/env/${encodeURIComponent(k)}?scope=production`, { value: v });
        }
        progress.textContent = "Starting the first deploy…";
        const d = await api("POST", `${pbase}/deployments`);
        go(`/deployments/${d.id}`);
      } catch (ex) {
        submit.disabled = false;
        progress.textContent = "";
        if (!created) return toast(ex.message, true);
        toast(`Project created, but: ${ex.message}`, true);
        go(`${pbase}/settings`);
      }
    },
  },
    h("h3", {}, "Deploy from"),
    picker,
    gitFields,
    staticFields,
    imageFields,
    h("div", { class: "fields" },
      field("Project name", name, "Its URL becomes <name>.<apps domain>"),
      field("Port", port, "The port your app listens on; detected from the image when it exposes one")),
    h("h3", {}, "Environment variables"),
    field("One KEY=value per line, for production. Stored encrypted.", envText),
    h("div", { class: "row" }, submit, progress),
  );
  mount(
    h("div", { class: "crumbs" }, link("/", "Projects"), " / New project"),
    h("div", { class: "head" }, h("div", {}, h("h1", {}, "New project"),
      h("div", { class: "sub" }, "Build a public git repository or run a Docker image. From your own machine, ",
        h("code", {}, "parcel deploy"), " uploads a local folder instead."))),
    form,
  );
  paintSource();
  srcInput().focus();
}

const TABS = [
  ["deployments", "Deployments"],
  ["previews", "Previews"],
  ["domains", "Domains"],
  ["env", "Environment"],
  ["databases", "Databases"],
  ["metrics", "Metrics"],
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
      h("div", { class: "row" },
        project.repo_url ? h("span", { class: "pill" }, `github.com/${project.repo_url} · ${project.prod_branch}`) : null,
        project.git_url ? h("span", { class: "pill" }, `${repoLabel(project.git_url)} · ${project.prod_branch}`) : null,
        project.git_url || project.build_type === "image" ? h("button", {
          class: live ? "" : "primary",
          title: project.git_url ? `Clone the latest commit of ${project.prod_branch} and build it` : `Pull ${project.image} again and run it`,
          onclick: async (e) => {
            e.target.disabled = true;
            try {
              const d = await api("POST", `${base}/deployments`);
              go(`/deployments/${d.id}`);
            } catch (ex) {
              toast(ex.message, true);
              e.target.disabled = false;
            }
          },
        }, project.git_url ? "Deploy latest" : "Pull and deploy") : null,
        live ? h("button", {
          title: "Restart the live build with current env vars and databases (no rebuild)",
          onclick: async (e) => {
            e.target.disabled = true;
            try {
              const d = await api("POST", `${base}/redeploy`);
              go(`/deployments/${d.id}`);
            } catch (ex) {
              toast(ex.message, true);
              e.target.disabled = false;
            }
          },
        }, "Redeploy") : null),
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
  const views = {
    deployments: deploymentsTab, previews: previewsTab, domains: domainsTab, env: envTab,
    databases: projectDatabasesTab, metrics: projectMetricsTab, settings: settingsTab,
  };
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
  if (!bits.length) bits.push({ image: "image", clone: "git" }[d.source_kind] || "CLI upload");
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
        git_url: f.get("git_url"),
        prod_branch: f.get("prod_branch"),
      };
      try {
        await api("PATCH", `/projects/${encodeURIComponent(project.name)}`, body);
        toast("Saved. Applies to the next deployment.");
        render();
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
      field("Git repository URL", inp("git_url", project.git_url, { type: "url", placeholder: "https://github.com/owner/repo" }), "Public repo, cloned on Deploy latest"),
      field("GitHub App repository", inp("repo", project.repo_url, { placeholder: "owner/repo" }), "Push to deploy; needs the Parcel GitHub App"),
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
  const sourceSlot = h("dd");
  const log = h("pre", { class: "log" });
  const paint = () => {
    statusSlot.replaceChildren(status(d.status));
    sourceSlot.replaceChildren(describeSource(d)); // a clone learns its commit mid-build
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
        h("dt", {}, "Source"), sourceSlot,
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

// ---------- databases ----------

const KINDS = { postgres: "PostgreSQL", mysql: "MySQL", redis: "Redis" };
const kb = (n) => (n < 1024 ? `${n} B` : n < 1 << 20 ? `${(n / 1024).toFixed(1)} KB` : `${(n / (1 << 20)).toFixed(1)} MB`);
const dbStatus = (sv) => h("span", { class: "status " + ({ running: "ready", creating: "building", failed: "failed" }[sv.status] || "") }, sv.status);
const policy = (sv) => (sv.backup_interval_hours ? `every ${sv.backup_interval_hours}h, keep ${sv.backup_keep}` : `manual, keep ${sv.backup_keep}`);

async function projectDatabasesTab(body, project) {
  const links = await api("GET", `/projects/${encodeURIComponent(project.name)}/services`);
  body.append(
    links.length
      ? h("div", { class: "panel" },
          h("table", {},
            h("thead", {}, h("tr", {}, h("th", {}, "Database"), h("th", {}, "Variable"), h("th", {}, "Deployments"))),
            h("tbody", {}, links.map((l) =>
              h("tr", {},
                h("td", {}, link(`/databases/${encodeURIComponent(l.service)}`, l.service), h("span", { class: "sub" }, ` · ${KINDS[l.kind]}`)),
                h("td", { class: "mono" }, l.env_prefix + (l.kind === "redis" ? "REDIS_URL" : "DATABASE_URL")),
                h("td", {}, l.scope),
              ))),
          ))
      : h("div", { class: "panel empty" }, "No databases linked. ", link("/databases", "Create or link one"), "."),
    h("div", { class: "hint" }, "Linked databases are injected as env vars. After linking or unlinking, press Redeploy."),
  );
}

async function databasesPage(signal) {
  document.title = "Databases · Parcel";
  const svs = await api("GET", "/services");
  if (signal.aborted) return;
  const name = h("input", { placeholder: "name, e.g. main", required: true, pattern: "[a-z0-9]([a-z0-9\\-]*[a-z0-9])?", size: 18 });
  const kind = h("select", {}, Object.entries(KINDS).map(([k, label]) => h("option", { value: k }, label)));
  const version = h("input", { placeholder: "version (optional)", size: 16 });
  mount(
    h("div", { class: "head" }, h("div", {}, h("h1", {}, "Databases"),
      h("div", { class: "sub" }, "Managed Postgres, MySQL and Redis with scheduled backups"))),
    h("form", {
      class: "row panel pad",
      onsubmit: async (e) => {
        e.preventDefault();
        const body = { name: name.value, kind: kind.value };
        if (version.value) body.version = version.value;
        try {
          const sv = await api("POST", "/services", body);
          toast(`Creating ${sv.name}…`);
          go(`/databases/${encodeURIComponent(sv.name)}`);
        } catch (ex) {
          toast(ex.message, true);
        }
      },
    }, name, kind, version, h("button", { class: "primary", type: "submit" }, "Create database")),
    svs.length
      ? h("div", { class: "grid spaced" },
          svs.map((sv) => {
            const c = link(`/databases/${encodeURIComponent(sv.name)}`,
              h("div", { class: "name" }, sv.name),
              h("div", { class: "sub mono" }, `${KINDS[sv.kind]} ${sv.version}`),
              h("div", { class: "meta" },
                dbStatus(sv),
                h("span", {}, sv.links.length ? `used by ${sv.links.map((l) => l.project).join(", ")}` : "not linked"),
                h("span", {}, `backups ${policy(sv)}`)));
            c.classList.add("panel", "card");
            return c;
          }))
      : h("div", { class: "hint" }, "No databases yet."),
  );
  if (svs.some((sv) => sv.status === "creating")) setTimeout(() => !signal.aborted && render(), 2500);
}

async function databasePage(signal, name) {
  document.title = `${name} · Parcel`;
  const base = `/services/${encodeURIComponent(name)}`;
  const [sv, backups, projects] = await Promise.all([api("GET", base), api("GET", `${base}/backups`), api("GET", "/projects")]);
  if (signal.aborted) return;

  const act = (fn, ok) => async (e) => {
    const b = e.target;
    b.disabled = true;
    try {
      await fn();
      if (ok) toast(ok);
      render();
    } catch (ex) {
      toast(ex.message, true);
      b.disabled = false;
    }
  };

  // Connection details, password hidden until asked for.
  const urlSlot = h("code", {}, `${sv.host}:${sv.port}`);
  const reveal = h("button", {
    class: "link",
    onclick: async () => {
      try {
        const c = await api("GET", `${base}/credentials`);
        urlSlot.textContent = c.url;
        reveal.remove();
      } catch (ex) {
        toast(ex.message, true);
      }
    },
  }, "Show connection URL");

  const linkProject = h("select", {}, projects.map((p) => h("option", { value: p.name }, p.name)));
  const linkPrefix = h("input", { placeholder: "prefix (optional)", pattern: "([A-Z][A-Z0-9_]*_)?", size: 16 });
  const linkScope = h("select", {}, ["all", "production", "preview"].map((x) => h("option", { value: x }, x)));
  const every = h("input", { type: "number", min: 0, value: sv.backup_interval_hours, size: 4 });
  const keep = h("input", { type: "number", min: 1, value: sv.backup_keep, size: 4 });

  const download = async (b) => {
    try {
      const res = await fetch(`/api/v1${base}/backups/${b.id}/download`, {
        headers: { Authorization: "Bearer " + localStorage.getItem(TOKEN_KEY) },
      });
      if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error || res.statusText);
      const fname = (res.headers.get("Content-Disposition") || "").match(/filename="([A-Za-z0-9._-]+)"/)?.[1] || `${b.id}.backup`;
      const a = h("a", { download: fname });
      a.href = URL.createObjectURL(await res.blob());
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 10000);
    } catch (ex) {
      toast(ex.message, true);
    }
  };

  const usage = h("div");
  mount(
    h("div", { class: "crumbs" }, link("/databases", "Databases"), " / ", sv.name),
    h("div", { class: "head" },
      h("div", {}, h("h1", {}, sv.name), h("div", { class: "sub" }, `${KINDS[sv.kind]} ${sv.version}`)),
      h("div", { class: "row" },
        sv.status === "failed" ? h("button", { onclick: act(() => api("POST", `${base}/retry`), "Starting again…") }, "Retry") : null,
        sv.status === "running" ? h("button", { class: "primary", onclick: act(() => api("POST", `${base}/backups`), "Backup started") }, "Back up now") : null),
    ),
    h("div", { class: "panel pad" },
      h("dl", { class: "kv" },
        h("dt", {}, "Status"), h("dd", {}, dbStatus(sv), sv.error ? h("div", { class: "err" }, sv.error) : null),
        h("dt", {}, "Address"), h("dd", {}, urlSlot, " ", reveal),
        h("dt", {}, "Apps get"), h("dd", { class: "mono" }, sv.env_var),
        h("dt", {}, "Created"), h("dd", {}, new Date(sv.created_at).toLocaleString()),
      ),
    ),

    h("h2", {}, "Usage"),
    usage,

    h("h2", {}, "Linked projects"),
    h("div", { class: "panel" },
      h("table", {},
        h("tbody", {},
          sv.links.map((l) => h("tr", {},
            h("td", {}, link(`/projects/${encodeURIComponent(l.project)}`, l.project)),
            h("td", { class: "mono" }, l.env_prefix + sv.env_var),
            h("td", {}, l.scope),
            h("td", { class: "actions" }, h("button", {
              class: "danger",
              onclick: (e) => confirm(`Unlink ${sv.name} from ${l.project}? It keeps working until the next deploy.`) &&
                act(() => api("DELETE", `${base}/links/${encodeURIComponent(l.project)}`), `Unlinked. Redeploy ${l.project} to apply.`)(e),
            }, "Unlink")))),
          h("tr", {}, h("td", { colspan: 4 },
            h("form", {
              class: "row",
              onsubmit: async (e) => {
                e.preventDefault();
                try {
                  await api("POST", `${base}/links`, { project: linkProject.value, env_prefix: linkPrefix.value, scope: linkScope.value });
                  toast(`Linked. Redeploy ${linkProject.value} to apply.`);
                  render();
                } catch (ex) {
                  toast(ex.message, true);
                }
              },
            }, linkProject, linkPrefix, linkScope, h("button", { type: "submit", disabled: !projects.length }, "Link project")))),
        ),
      ),
    ),

    h("h2", {}, "Backups"),
    h("form", {
      class: "row hint",
      onsubmit: async (e) => {
        e.preventDefault();
        try {
          await api("PATCH", base, { backup_interval_hours: Number(every.value), backup_keep: Number(keep.value) });
          toast("Backup schedule saved");
        } catch (ex) {
          toast(ex.message, true);
        }
      },
    }, "Every", every, "hours (0 = manual only), keep", keep, h("button", { type: "submit" }, "Save")),
    backups.length
      ? h("div", { class: "panel" },
          h("table", {},
            h("thead", {}, h("tr", {}, h("th", {}, "Backup"), h("th", {}, "Status"), h("th", { class: "hide-sm" }, "Trigger"),
              h("th", {}, "Created"), h("th", { class: "hide-sm" }, "Size"), h("th"))),
            h("tbody", {}, backups.map((b) => h("tr", {},
              h("td", { class: "mono" }, b.id),
              h("td", {}, h("span", { class: "status " + (b.status === "done" ? "ready" : b.status === "running" ? "building" : "failed") }, b.status),
                b.error ? h("div", { class: "sub" }, b.error) : null),
              h("td", { class: "hide-sm" }, b.trigger),
              h("td", { class: "sub" }, ago(b.created_at)),
              h("td", { class: "hide-sm" }, b.status === "done" ? `${kb(b.size_bytes)}${b.remote_key ? " · offsite" : ""}` : ""),
              h("td", { class: "actions" },
                b.status === "done" ? [
                  h("button", { class: "link", onclick: () => download(b) }, "Download"), "  ",
                  h("button", {
                    onclick: async (e) => {
                      const typed = prompt(`Restore ${sv.name} from ${b.id}?\n\nThis replaces the current data. A safety backup is taken first.\nType the database name to confirm:`);
                      if (typed !== sv.name) return;
                      e.target.disabled = true;
                      toast("Restoring…");
                      try {
                        const r = await api("POST", `${base}/backups/${b.id}/restore`);
                        toast(`Restored. Previous data saved as ${r.safety_backup.id}`);
                        render();
                      } catch (ex) {
                        toast(ex.message, true);
                        render();
                      }
                    },
                  }, "Restore"), "  ",
                ] : null,
                b.status !== "running" ? h("button", {
                  class: "danger",
                  onclick: (e) => confirm(`Delete backup ${b.id}? This removes the file (and its offsite copy).`) &&
                    act(() => api("DELETE", `${base}/backups/${b.id}`), "Backup deleted")(e),
                }, "Delete") : null,
              ),
            ))),
          ))
      : h("div", { class: "panel empty" }, "No backups yet."),

    h("h2", { class: "err" }, "Danger zone"),
    h("div", { class: "panel pad row" },
      h("span", { class: "sub" }, "Deleting removes the container, all data and all backups, including offsite copies."),
      h("button", {
        class: "danger",
        onclick: async (e) => {
          const typed = prompt(`Permanently delete ${sv.name}, its data and every backup?\nType the database name to confirm:`);
          if (typed !== sv.name) return;
          e.target.disabled = true;
          try {
            await api("DELETE", `${base}?force=true`);
            toast(`Deleted ${sv.name}`);
            go("/databases");
          } catch (ex) {
            toast(ex.message, true);
            e.target.disabled = false;
          }
        },
      }, "Delete database")),
  );
  if (sv.status === "creating" || backups.some((b) => b.status === "running")) {
    setTimeout(() => !signal.aborted && render(), 2500);
  } else {
    await metricsView(usage, signal, "service", sv.name);
  }
}

// ---------- charts ----------
// Small single-axis line charts: one measure per chart (small multiples,
// never two y-scales), 2px lines, hairline grid, a crosshair tooltip and a
// data table for screen readers and the low-contrast case.

const SVGNS = "http://www.w3.org/2000/svg";
function s(tag, attrs = {}, ...children) {
  const el = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs)) if (v != null) el.setAttribute(k, v);
  for (const c of children.flat(Infinity)) if (c != null) el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  return el;
}

const fmt = {
  cores: (v) => (v >= 10 ? v.toFixed(0) : v >= 1 ? v.toFixed(1) : v.toFixed(2)),
  bytes: (v) => {
    const u = ["B", "KiB", "MiB", "GiB", "TiB"];
    let i = 0;
    while (v >= 1024 && i < u.length - 1) (v /= 1024), i++;
    return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${u[i]}`;
  },
  rate: (v) => fmt.bytes(v) + "/s",
};

function niceMax(v) {
  if (v <= 0) return 1;
  const p = 10 ** Math.floor(Math.log10(v));
  for (const m of [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) if (m * p >= v) return m * p;
  return 10 * p;
}

const timeLabel = (t, span) =>
  new Date(t * 1000).toLocaleString([], span > 86400 ? { weekday: "short", hour: "2-digit", minute: "2-digit" } : { hour: "2-digit", minute: "2-digit" });

// lineChart({ title, series: [{ name, slot, points: [[t, v]] }], format, from, to, bucket, ref: { value, label } })
function lineChart(o) {
  const W = 640, H = 170, L = 52, R = o.series.length > 1 ? 44 : 12, T = 12, B = 24;
  const pw = W - L - R, ph = H - T - B;
  const span = o.to - o.from;
  const all = o.series.flatMap((x) => x.points.map((p) => p[1]));
  const top = niceMax(Math.max(o.ref?.value || 0, ...all, 0) * 1.08);
  const X = (t) => L + ((t - o.from) / span) * pw;
  const Y = (v) => T + ph - (v / top) * ph;

  const grid = [0, 0.5, 1].map((f) => {
    const y = T + ph - f * ph;
    return [
      s("line", { x1: L, x2: L + pw, y1: y, y2: y, class: "grid" }),
      s("text", { x: L - 8, y: y + 4, class: "tick", "text-anchor": "end" }, o.format(top * f)),
    ];
  });
  const xticks = [o.from, o.from + span / 2, o.to].map((t, i) =>
    s("text", { x: X(t), y: H - 6, class: "tick", "text-anchor": ["start", "middle", "end"][i] }, timeLabel(t, span)));

  // Break lines across gaps (parceld was down, or nothing was running).
  const path = (pts) => {
    let d = "", prev = null;
    for (const [t, v] of pts) {
      d += (prev != null && t - prev <= o.bucket * 2.5 ? "L" : "M") + X(t).toFixed(1) + " " + Y(v).toFixed(1);
      prev = t;
    }
    return d;
  };
  const lines = o.series.map((x) =>
    s("path", { d: path(x.points), class: `series s${x.slot}`, fill: "none" }));
  // Name each line at its end when there are several (the legend repeats it).
  const ends = o.series.length > 1
    ? o.series.filter((x) => x.points.length).map((x) => {
        const [t, v] = x.points[x.points.length - 1];
        return s("text", { x: X(t) + 6, y: Y(v) + 4, class: "endlabel" }, x.name);
      })
    : [];
  if (ends.length === 2 && Math.abs(ends[0].getAttribute("y") - ends[1].getAttribute("y")) < 12) {
    // Too close to read apart: let the legend and tooltip carry the names.
    ends.length = 0;
  }
  const ref = o.ref?.value
    ? [
        s("line", { x1: L, x2: L + pw, y1: Y(o.ref.value), y2: Y(o.ref.value), class: "refline" }),
        s("text", { x: L + pw, y: Y(o.ref.value) - 5, class: "tick", "text-anchor": "end" }, `${o.ref.label} ${o.format(o.ref.value)}`),
      ]
    : [];

  const cross = s("line", { y1: T, y2: T + ph, class: "cross", visibility: "hidden" });
  const dots = o.series.map((x) => s("circle", { r: 4, class: `dot s${x.slot}`, visibility: "hidden" }));
  const hit = s("rect", { x: L, y: T, width: pw, height: ph, fill: "transparent" });
  const svg = s("svg", { viewBox: `0 0 ${W} ${H}`, role: "img", "aria-label": `${o.title} chart` },
    grid, ref, lines, ends, xticks, cross, dots, hit);

  const tip = h("div", { class: "charttip", hidden: true });
  const wrap = h("div", { class: "chartwrap" }, svg, tip);
  const times = [...new Set(o.series.flatMap((x) => x.points.map((p) => p[0])))].sort((a, b) => a - b);
  const move = (ev) => {
    if (!times.length) return;
    const box = svg.getBoundingClientRect();
    const t = o.from + ((ev.clientX - box.left) / box.width * W - L) / pw * span;
    const near = times.reduce((a, b) => (Math.abs(b - t) < Math.abs(a - t) ? b : a));
    cross.setAttribute("x1", X(near));
    cross.setAttribute("x2", X(near));
    cross.setAttribute("visibility", "visible");
    tip.replaceChildren(h("div", { class: "sub" }, new Date(near * 1000).toLocaleString()));
    o.series.forEach((x, i) => {
      const p = x.points.find((q) => q[0] === near);
      dots[i].setAttribute("visibility", p ? "visible" : "hidden");
      if (!p) return;
      dots[i].setAttribute("cx", X(p[0]));
      dots[i].setAttribute("cy", Y(p[1]));
      tip.append(h("div", {}, o.series.length > 1 ? h("span", { class: `key s${x.slot}` }) : null,
        o.series.length > 1 ? `${x.name} ` : "", h("b", {}, o.format(p[1]))));
    });
    tip.hidden = false;
    const px = (X(near) / W) * box.width;
    tip.style.left = Math.min(Math.max(px + 12, 0), box.width - 150) + "px";
  };
  hit.addEventListener("pointermove", move);
  hit.addEventListener("pointerleave", () => {
    tip.hidden = true;
    cross.setAttribute("visibility", "hidden");
    dots.forEach((d) => d.setAttribute("visibility", "hidden"));
  });

  const latest = o.series.map((x) => x.points.length ? o.format(x.points[x.points.length - 1][1]) : "–");
  const legend = o.series.length > 1
    ? h("div", { class: "legend" }, o.series.map((x) => h("span", {}, h("span", { class: `key s${x.slot}` }), x.name)))
    : null;
  const table = h("details", { class: "datatable" }, h("summary", {}, "Data"),
    h("table", {},
      h("thead", {}, h("tr", {}, h("th", {}, "Time"), o.series.map((x) => h("th", {}, x.name)))),
      h("tbody", {}, times.slice().reverse().map((t) => h("tr", {},
        h("td", {}, new Date(t * 1000).toLocaleString()),
        o.series.map((x) => {
          const p = x.points.find((q) => q[0] === t);
          return h("td", {}, p ? o.format(p[1]) : "–");
        }))))));
  return h("div", { class: "panel chart" },
    h("div", { class: "charthead" }, h("span", {}, o.title),
      h("span", { class: "now" }, o.series.length > 1 ? o.series.map((x, i) => `${x.name} ${latest[i]}`).join(" · ") : latest[0])),
    legend, wrap, table);
}

// metricsView shows a scope's charts with a range picker, refreshing
// while the page is open.
async function metricsView(body, signal, scope, ref, extra = {}) {
  let range = sessionStorage.getItem("parcel.range") || "1h";
  const picker = h("div", { class: "row rangepick", role: "group", "aria-label": "Time range" });
  const charts = h("div", { class: "charts" });
  body.append(picker, charts);
  const draw = async () => {
    const q = new URLSearchParams({ scope, range });
    if (ref) q.set("ref", ref);
    const m = await api("GET", `/metrics?${q}`);
    if (signal.aborted) return;
    picker.replaceChildren(...["1h", "6h", "24h", "7d"].map((r) =>
      h("button", { class: r === range ? "on" : null, "aria-pressed": String(r === range),
        onclick: () => { range = r; sessionStorage.setItem("parcel.range", r); draw(); } }, r)));
    const to = Math.floor(Date.now() / 1000), from = to - { "1h": 3600, "6h": 21600, "24h": 86400, "7d": 604800 }[range];
    const pts = (f) => m.points.map((p) => [p.ts, f(p)]);
    const last = m.points[m.points.length - 1];
    if (!m.points.length) {
      charts.replaceChildren(h("div", { class: "panel empty" },
        scope === "host" ? "No samples yet. Parcel records usage every minute." : "No usage recorded in this period: nothing was running."));
      return;
    }
    const base = { from, to, bucket: m.bucket_seconds };
    const restarts = m.points.reduce((a, p) => a + p.restarts, 0);
    // CPU and memory of the host come from Linux's /proc; elsewhere (a
    // Mac running parceld for development) only disk is known.
    const hostBlind = scope === "host" && m.points.every((p) => !p.mem_limit);
    const list = hostBlind ? [h("div", { class: "panel pad sub" },
      "CPU and memory of the machine are read from /proc, which this OS doesn't have. Apps and databases still report theirs.")] : [
      lineChart({ ...base, title: scope === "host" ? "CPU (cores busy)" : "CPU (cores)", format: fmt.cores,
        series: [{ name: "CPU", slot: 1, points: pts((p) => p.cpu) }],
        ref: extra.cpus ? { value: extra.cpus, label: "all" } : null }),
      lineChart({ ...base, title: "Memory", format: fmt.bytes,
        series: [{ name: "Memory", slot: 1, points: pts((p) => p.mem_bytes) }],
        ref: last.mem_limit ? { value: last.mem_limit, label: scope === "host" ? "total" : "limit" } : null }),
    ];
    if (scope === "host") {
      list.push(lineChart({ ...base, title: "Disk (data directory)", format: fmt.bytes,
        series: [{ name: "Disk", slot: 1, points: pts((p) => p.disk_used) }],
        ref: last.disk_total ? { value: last.disk_total, label: "size" } : null }));
    } else {
      list.push(lineChart({ ...base, title: "Network", format: fmt.rate, series: [
        { name: "In", slot: 1, points: pts((p) => p.net_rx) },
        { name: "Out", slot: 2, points: pts((p) => p.net_tx) },
      ] }));
    }
    charts.replaceChildren(...list,
      restarts ? h("div", { class: "panel pad err" }, `${restarts} container restart${restarts > 1 ? "s" : ""} in this period.`) : "");
  };
  await draw();
  const timer = setInterval(() => (signal.aborted ? clearInterval(timer) : draw().catch(() => {})), 60000);
}

async function projectMetricsTab(body, project, deps, signal) {
  body.append(h("p", { class: "sub" }, "All of this project's containers, production and previews, sampled every minute."));
  await metricsView(body, signal, "project", project.name);
}

// ---------- server ----------

let mePromise;
const whoami = () => (mePromise ||= api("GET", "/whoami").catch((e) => { mePromise = null; throw e; }));

async function serverPage(signal) {
  document.title = "Server · Parcel";
  const [me, sys, summary, alerts] = await Promise.all([
    whoami(), api("GET", "/system"), api("GET", "/metrics/summary"), api("GET", "/alerts?limit=20"),
  ]);
  if (signal.aborted) return;
  const owner = me.role === "owner";
  const act = (fn, ok) => async (e) => {
    const b = e.target;
    b.disabled = true;
    try {
      const r = await fn();
      if (ok) toast(typeof ok === "function" ? ok(r) : ok);
      render();
    } catch (ex) {
      toast(ex.message, true);
      b.disabled = false;
    }
  };

  const up = sys.update;
  const updateText = !up ? "–"
    : up.disabled ? "Not checked (development build, or PARCEL_UPDATE_CHECK=off)"
    : up.available ? h("span", {}, h("b", {}, `${up.latest.version} is available. `), "On the server run ", h("code", {}, "sudo parceld update"), " · ", ext(up.latest.url, "release notes"))
    : up.error ? `Couldn't check: ${up.error}`
    : up.latest ? `Up to date (latest ${up.latest.version})` : "Checking…";

  const charts = h("div");
  const t = sys.tunnel;
  mount(
    h("div", { class: "head" },
      h("div", {}, h("h1", {}, "Server"),
        h("div", { class: "sub" }, `parceld ${sys.version}`, sys.host ? ` · ${sys.host.NCPU} CPUs · ${fmt.bytes(sys.host.MemTotal)} RAM · Docker ${sys.host.ServerVersion}` : "")),
    ),
    up?.available ? h("div", { class: "panel pad banner" }, updateText) : null,

    h("h2", {}, "Usage"),
    charts,

    h("h2", {}, "Running now"),
    summary.projects.length + summary.services.length
      ? h("div", { class: "panel" }, h("table", {},
          h("thead", {}, h("tr", {}, h("th", {}, "Name"), h("th", {}, "Type"), h("th", {}, "CPU"), h("th", {}, "Memory"),
            h("th", { class: "hide-sm" }, "Network in / out"), h("th", { class: "hide-sm" }, "Containers"))),
          h("tbody", {}, [
            ...summary.projects.map((p) => [p, "app", `/projects/${encodeURIComponent(p.name)}/metrics`]),
            ...summary.services.map((d) => [d, KINDS[d.kind] || d.kind, `/databases/${encodeURIComponent(d.name)}`]),
          ].map(([x, kind, to]) => h("tr", {},
            h("td", {}, link(to, x.name)), h("td", { class: "sub" }, kind),
            h("td", {}, fmt.cores(x.sample.cpu)),
            h("td", {}, fmt.bytes(x.sample.mem_bytes), x.sample.mem_limit ? h("span", { class: "sub" }, ` / ${fmt.bytes(x.sample.mem_limit)}`) : ""),
            h("td", { class: "hide-sm" }, `${fmt.rate(x.sample.net_rx)} / ${fmt.rate(x.sample.net_tx)}`),
            h("td", { class: "hide-sm" }, x.sample.containers),
          )))))
      : h("div", { class: "panel empty" }, "Nothing is running."),

    h("h2", {}, "Server"),
    h("div", { class: "panel pad" }, h("dl", { class: "kv" },
      h("dt", {}, "Updates"), h("dd", {}, updateText),
      t ? [h("dt", {}, "Tunnel"), h("dd", {},
        h("span", { class: "status " + (t.state === "healthy" ? "ready" : "failed") }, t.state),
        ` · ${t.connections} connection${t.connections === 1 ? "" : "s"} · cloudflared ${t.container}`,
        t.error ? h("div", { class: "err" }, t.error) : null,
        Object.entries(t.dns_errors || {}).map(([host, e]) => h("div", { class: "err" }, `${host}: ${e}`)))] : null,
      h("dt", {}, "Upkeep"), h("dd", {},
        sys.pruning ? "Running now…"
          : sys.upkeep ? `Last run ${ago(sys.upkeep.finished_at)}, freed ${fmt.bytes(sys.upkeep.bytes_reclaimed)}.`
          : "Runs daily: removes unused images, old build cache and expired records.",
        (sys.upkeep?.orphan_volumes || []).map((v) => h("div", { class: "sub" }, `Volume ${v} belongs to no database.`)),
        owner ? h("div", { class: "spaced" }, h("button", {
          onclick: act(() => api("POST", "/system/prune"), (r) => `Freed ${fmt.bytes(r.bytes_reclaimed)}`),
        }, "Clean up now")) : null),
      h("dt", {}, "Keeps"), h("dd", { class: "sub" }, `Metrics ${sys.retention.metrics}, alerts ${sys.retention.alerts}, audit log ${sys.retention.audit}`),
    )),

    h("h2", {}, "Alerts"),
    alerts.length
      ? h("div", { class: "panel" }, h("table", {}, h("tbody", {}, alerts.map((a) => h("tr", {},
          h("td", {}, h("span", { class: "status " + ({ critical: "failed", warning: "building", resolved: "ready" }[a.level] || "") }, a.level)),
          h("td", {}, a.title, a.body ? h("div", { class: "sub alertbody" }, a.body) : null),
          h("td", { class: "sub" }, ago(a.at)),
          h("td", { class: "sub hide-sm" }, a.delivered ? "sent" : `not sent: ${a.error}`)))))
      )
      : h("div", { class: "panel empty" }, "No alerts. Parcel alerts on failed production deploys, crash loops, out-of-memory kills, a full disk and failed scheduled backups."),
    owner ? await channelsSection(act, sys.email_alerts) : null,

    owner ? await peopleSection(act, me) : null,
    await tokensSection(act),
    owner ? await auditSection() : null,
  );
  await metricsView(charts, signal, "host", "", { cpus: sys.host?.NCPU });
}

async function channelsSection(act, email) {
  const chs = await api("GET", "/alerts/channels");
  const kind = h("select", {}, ["discord", "slack", "webhook", ...(email ? ["email"] : [])].map((k) => h("option", { value: k }, k)));
  const target = h("input", { placeholder: "webhook URL, or email addresses", required: true, size: 40 });
  const name = h("input", { placeholder: "name (optional)", size: 14 });
  return [
    h("h3", {}, "Where alerts go"),
    h("div", { class: "panel" }, h("table", {}, h("tbody", {},
      chs.map((c) => h("tr", {},
        h("td", {}, c.name), h("td", { class: "sub" }, c.kind), h("td", { class: "mono sub" }, c.target),
        h("td", { class: "actions" },
          h("button", { onclick: act(() => api("POST", `/alerts/channels/${encodeURIComponent(c.name)}/test`), "Test alert delivered") }, "Send test"), "  ",
          h("button", { class: "danger", onclick: (e) => confirm(`Stop sending alerts to ${c.name}?`) && act(() => api("DELETE", `/alerts/channels/${encodeURIComponent(c.name)}`), "Removed")(e) }, "Remove")))),
      h("tr", {}, h("td", { colspan: 4 }, h("form", {
        class: "row",
        onsubmit: (e) => {
          e.preventDefault();
          act(() => api("POST", "/alerts/channels", { kind: kind.value, target: target.value, name: name.value || kind.value }), "Added. Send a test to check it.")(
            { target: e.target.querySelector("button") });
        },
      }, kind, target, name, h("button", { type: "submit" }, "Add")))),
    ))),
    email ? null : h("div", { class: "hint" }, "Email alerts need PARCEL_SMTP_HOST and PARCEL_SMTP_FROM on the server."),
  ];
}

async function peopleSection(act, me) {
  const users = await api("GET", "/users");
  const email = h("input", { type: "email", placeholder: "email", required: true, size: 26 });
  const role = h("select", {}, h("option", { value: "member" }, "member"), h("option", { value: "owner" }, "owner"));
  const created = h("div");
  return [
    h("h2", {}, "People"),
    h("div", { class: "panel" }, h("table", {},
      h("thead", {}, h("tr", {}, h("th", {}, "Email"), h("th", {}, "Role"), h("th", { class: "hide-sm" }, "Last active"), h("th"))),
      h("tbody", {},
        users.map((u) => h("tr", {},
          h("td", {}, u.email, u.id === me.id ? h("span", { class: "sub" }, " (you)") : ""),
          h("td", {}, u.id === me.id ? u.role : h("select", {
            "aria-label": `Role of ${u.email}`,
            onchange: (e) => act(() => api("PATCH", `/users/${encodeURIComponent(u.email)}`, { role: e.target.value }), `${u.email} is now a ${e.target.value}`)(e),
          }, ["member", "owner"].map((r) => h("option", { value: r, selected: r === u.role }, r)))),
          h("td", { class: "sub hide-sm" }, u.last_used_at ? ago(u.last_used_at) : "never"),
          h("td", { class: "actions" }, u.id === me.id ? null : h("button", {
            class: "danger",
            onclick: (e) => confirm(`Remove ${u.email}? Their tokens stop working at once.`) &&
              act(() => api("DELETE", `/users/${encodeURIComponent(u.email)}`), `Removed ${u.email}`)(e),
          }, "Remove")))),
        h("tr", {}, h("td", { colspan: 4 }, h("form", {
          class: "row",
          onsubmit: async (e) => {
            e.preventDefault();
            try {
              const r = await api("POST", "/users", { email: email.value, role: role.value });
              created.replaceChildren(h("div", { class: "panel pad banner" },
                h("div", {}, `Added ${r.user.email}. Send them this login command; the token won't be shown again:`),
                h("pre", { class: "log" }, `parcel login --server ${location.origin} --token ${r.token}`),
                h("div", { class: "sub" }, "They can also paste the token into this dashboard's sign-in page.")));
              email.value = "";
            } catch (ex) {
              toast(ex.message, true);
            }
          },
        }, email, role, h("button", { type: "submit" }, "Add person"))))),
    )),
    created,
    h("div", { class: "hint" }, "Members deploy and manage projects and databases. Only owners manage people, alert channels and upkeep, read the audit log, and delete databases."),
  ];
}

async function tokensSection(act) {
  const toks = await api("GET", "/tokens");
  const name = h("input", { placeholder: "token name, e.g. ci", required: true, size: 20 });
  const created = h("div");
  return [
    h("h2", {}, "Your API tokens"),
    h("div", { class: "panel" }, h("table", {}, h("tbody", {},
      toks.map((t) => h("tr", {},
        h("td", {}, t.name, t.current ? h("span", { class: "sub" }, " (this browser)") : ""),
        h("td", { class: "sub" }, t.last_used_at ? `used ${ago(t.last_used_at)}` : "never used"),
        h("td", { class: "sub hide-sm" }, `created ${ago(t.created_at)}`),
        h("td", { class: "actions" }, t.current ? null : h("button", {
          class: "danger", onclick: (e) => confirm(`Revoke ${t.name}?`) && act(() => api("DELETE", `/tokens/${t.id}`), "Revoked")(e),
        }, "Revoke")))),
      h("tr", {}, h("td", { colspan: 4 }, h("form", {
        class: "row",
        onsubmit: async (e) => {
          e.preventDefault();
          try {
            const r = await api("POST", "/tokens", { name: name.value });
            created.replaceChildren(h("div", { class: "panel pad banner" },
              h("div", {}, `Token "${r.name}" (copy it now; it won't be shown again):`), h("pre", { class: "log" }, r.token)));
            name.value = "";
          } catch (ex) {
            toast(ex.message, true);
          }
        },
      }, name, h("button", { type: "submit" }, "Create token")))),
    ))),
    created,
  ];
}

async function auditSection() {
  const log = await api("GET", "/audit?limit=50");
  return [
    h("h2", {}, "Audit log"),
    log.length
      ? h("div", { class: "panel" }, h("table", {},
          h("thead", {}, h("tr", {}, h("th", {}, "When"), h("th", {}, "Who"), h("th", {}, "Action"), h("th", { class: "hide-sm" }, "Target"), h("th", {}, "Result"))),
          h("tbody", {}, log.map((e) => h("tr", {},
            h("td", { class: "sub" }, ago(e.at)), h("td", {}, e.actor), h("td", { class: "mono" }, e.action),
            h("td", { class: "mono sub hide-sm" }, e.target || ""),
            h("td", {}, e.status >= 400 ? h("span", { class: "err" }, `failed (${e.status})`) : "ok"))))))
      : h("div", { class: "panel empty" }, "Nothing recorded yet."),
    h("div", { class: "hint" }, "Every change made through the API or dashboard, with who made it and from where. Kept for a year."),
  ];
}

render();
