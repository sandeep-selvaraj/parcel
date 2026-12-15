import { useState } from "preact/hooks";
import { api, appPath, enc, navigate, toast } from "../lib";
import type { Deployment } from "../model";
import { Button, Code, Field, Input, Select, TextArea, cx } from "../ui";

// nameFrom suggests an app name from a repository URL or image reference.
export function nameFrom(src: string) {
  let base = src.trim().replace(/[?#].*$/, "").replace(/\/+$/, "").replace(/\.git$/, "");
  base = base.split("/").pop() || "";
  base = base.split("@")[0].split(":")[0];
  return base.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40).replace(/-+$/, "");
}

// parseEnv reads KEY=value lines, skipping blanks and # comments.
export function parseEnv(text: string) {
  const vars: [string, string][] = [];
  for (const [i, raw] of text.split("\n").entries()) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    const key = (eq < 0 ? line : line.slice(0, eq)).replace(/^export\s+/, "").trim();
    if (eq < 0 || !/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) throw new Error(`Variables, line ${i + 1}: write it as NAME=value`);
    let value = line.slice(eq + 1).trim();
    if (value.length > 1 && value[0] === value.at(-1) && (value[0] === '"' || value[0] === "'")) value = value.slice(1, -1);
    vars.push([key, value]);
  }
  return vars;
}

type Source = "git" | "image";

export function NewApp() {
  const [source, setSource] = useState<Source>((sessionStorage.getItem("parcel.newsource") as Source) === "image" ? "image" : "git");
  const [f, setF] = useState({ git_url: "", branch: "main", root_dir: "", build_type: "auto", build_command: "", output_dir: "", image: "", name: "", port: "", env: "" });
  const [nameTouched, setNameTouched] = useState(false);
  const [progress, setProgress] = useState("");
  const set = (k: keyof typeof f) => (e: Event) => {
    const v = (e.currentTarget as HTMLInputElement).value;
    const n = { ...f, [k]: v };
    if ((k === "git_url" || k === "image") && !nameTouched) n.name = nameFrom(v);
    if (k === "name") setNameTouched(v !== "");
    setF(n);
  };
  const pick = (s: Source) => {
    setSource(s);
    sessionStorage.setItem("parcel.newsource", s);
    if (!nameTouched) setF({ ...f, name: nameFrom(s === "git" ? f.git_url : f.image) });
  };
  const isStatic = source === "git" && f.build_type === "static";

  const submit = async (e: Event) => {
    e.preventDefault();
    let vars: [string, string][];
    try {
      vars = parseEnv(f.env);
    } catch (ex) {
      return toast((ex as Error).message, true);
    }
    const body: Record<string, unknown> = { name: f.name.trim() };
    if (f.port && !isStatic) body.port = Number(f.port);
    if (source === "git") {
      Object.assign(body, { git_url: f.git_url.trim(), prod_branch: f.branch.trim() || "main", build_type: f.build_type });
      if (f.root_dir.trim()) body.root_dir = f.root_dir.trim();
      if (isStatic) Object.assign(body, { build_command: f.build_command, output_dir: f.output_dir });
    } else Object.assign(body, { build_type: "image", image: f.image.trim() });

    const base = `/projects/${enc(body.name as string)}`;
    let created = false;
    try {
      setProgress("Creating the app…");
      await api("POST", "/projects", body);
      created = true;
      for (const [i, [k, v]] of vars.entries()) {
        setProgress(`Saving variables (${i + 1} of ${vars.length})…`);
        await api("PUT", `${base}/env/${enc(k)}?scope=production`, { value: v });
      }
      setProgress("Starting the first deploy…");
      const d = await api<Deployment>("POST", `${base}/deployments`);
      navigate(`/deployments/${d.id}`);
    } catch (ex) {
      setProgress("");
      if (!created) return toast((ex as Error).message, true);
      toast(`The app was created, but: ${(ex as Error).message}`, true);
      navigate(appPath(body.name as string, "settings"));
    }
  };

  const busy = progress !== "";
  return (
    <form onSubmit={submit} class="grid max-w-3xl gap-8">
      <p class="text-ink-2">
        Parcel builds your app, runs it and gives it an address. Developers can also run <Code>parcel deploy</Code> in an app's folder to upload it from their computer.
      </p>

      <fieldset class="grid gap-4">
        <legend class="mb-3 text-xs font-bold uppercase tracking-[0.06em] text-mute">1 · Where is the app?</legend>
        <div class="grid gap-3 sm:grid-cols-2" role="radiogroup" aria-label="Where is the app">
          {(
            [
              ["git", "In a git repository", "Code on GitHub, GitLab, Codeberg or similar. Parcel builds it."],
              ["image", "In a Docker image", "A ready-made image, such as nginx:alpine. Parcel runs it as is."],
            ] as [Source, string, string][]
          ).map(([id, title, desc]) => (
            <button
              type="button"
              role="radio"
              aria-checked={source === id}
              onClick={() => pick(id)}
              class={cx(
                "rounded-lg border-2 px-4 py-3 text-left transition-colors duration-150",
                source === id ? "border-mag bg-mag-wash" : "border-line hover:border-line-strong",
              )}
            >
              <span class="block font-bold">{title}</span>
              <span class="mt-0.5 block text-sm text-ink-2">{desc}</span>
            </button>
          ))}
        </div>
        {source === "git" ? (
          <>
            <Field label="Repository address" hint="It must be public. Private repositories deploy through the GitHub App or the CLI.">
              <Input type="url" value={f.git_url} onInput={set("git_url")} placeholder="https://github.com/owner/repo" required autocomplete="off" autofocus />
            </Field>
            <div class="grid gap-4 sm:grid-cols-2">
              <Field label="Branch" hint="This branch goes live">
                <Input value={f.branch} onInput={set("branch")} pattern="[A-Za-z0-9._\/\-]+" />
              </Field>
              <Field label="App folder" hint="Leave empty if the app is at the top">
                <Input value={f.root_dir} onInput={set("root_dir")} placeholder="." />
              </Field>
            </div>
            <Field label="How should it be built?" hint="Automatic recognises Node, Python, Go, PHP and more.">
              <Select value={f.build_type} onChange={set("build_type")}>
                <option value="auto">Automatic: use the Dockerfile if there is one, otherwise detect</option>
                <option value="dockerfile">Dockerfile</option>
                <option value="static">Static website (HTML, CSS and JavaScript files)</option>
              </Select>
            </Field>
            {isStatic && (
              <div class="grid gap-4 sm:grid-cols-2">
                <Field label="Build command" hint="Optional">
                  <Input value={f.build_command} onInput={set("build_command")} placeholder="npm run build" class="font-mono" />
                </Field>
                <Field label="Output folder" hint="Usually dist, build or public">
                  <Input value={f.output_dir} onInput={set("output_dir")} placeholder="Detect automatically" class="font-mono" />
                </Field>
              </div>
            )}
          </>
        ) : (
          <Field label="Image" hint="From Docker Hub or any public registry">
            <Input value={f.image} onInput={set("image")} placeholder="nginx:alpine or ghcr.io/owner/app:tag" required autocomplete="off" autofocus />
          </Field>
        )}
      </fieldset>

      <fieldset class="grid gap-4">
        <legend class="mb-3 text-xs font-bold uppercase tracking-[0.06em] text-mute">2 · Name it</legend>
        <div class="grid gap-4 sm:grid-cols-[minmax(0,1fr)_12rem]">
          <Field label="App name" hint="Lowercase letters, digits and dashes. It becomes part of the address.">
            <Input value={f.name} onInput={set("name")} required pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" maxLength={40} placeholder="my-app" autocomplete="off" spellcheck={false} />
          </Field>
          {!isStatic && (
            <Field label="Port" hint="Leave empty to detect">
              <Input type="number" min={1} max={65535} value={f.port} onInput={set("port")} placeholder="Detect" />
            </Field>
          )}
        </div>
      </fieldset>

      <fieldset class="grid gap-4">
        <legend class="mb-3 text-xs font-bold uppercase tracking-[0.06em] text-mute">3 · Variables (optional)</legend>
        <Field label="Settings and secrets the app reads" hint="One NAME=value per line. Stored encrypted. You can change them later.">
          <TextArea rows={4} spellcheck={false} value={f.env} onInput={set("env")} placeholder={"DATABASE_URL=postgres://…\nGREETING=hello"} />
        </Field>
      </fieldset>

      <div class="flex flex-wrap items-center gap-4">
        <Button kind="primary" type="submit" disabled={busy}>
          Create and deploy
        </Button>
        <span class="text-sm text-mute" role="status">
          {progress}
        </span>
      </div>
    </form>
  );
}
