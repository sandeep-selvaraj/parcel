import { useEffect, useRef, useState } from "preact/hooks";
import { ago, api, appPath, bare, enc, navigate, safeURL, stream, toast, when } from "../lib";
import { deployForm, deployWords, explain, inFlight, sourceWords, type Deployment, type Project } from "../model";
import { Button, ErrorBox, Ext, LinkButton, Panel, RouteLine, SectionTitle, Skeleton, Status, confirmAction } from "../ui";

export function DeploymentPage({ id }: { id: string }) {
  const [d, setD] = useState<Deployment | null>(null);
  const [project, setProject] = useState<Project | null>(null);
  const [error, setError] = useState<Error | null>(null);
  const [log, setLog] = useState<string[]>([]);
  const [ended, setEnded] = useState("");
  const pre = useRef<HTMLPreElement>(null);
  const stick = useRef(true);

  useEffect(() => {
    const ac = new AbortController();
    let loaded = false;
    (async () => {
      try {
        const dep = await api<Deployment>("GET", `/deployments/${enc(id)}`);
        loaded = true;
        const projects = await api<Project[]>("GET", "/projects");
        if (ac.signal.aborted) return;
        setD(dep);
        setProject(projects.find((p) => p.id === dep.project_id) ?? null);
        let cur = dep;
        await stream(`/deployments/${enc(id)}/events`, ac.signal, (event, data) => {
          if (event === "log") {
            setLog((l) => [...l, data]);
            if (cur.status === "queued") setD((cur = { ...cur, status: "building" }));
          } else if (event === "status") setD((cur = JSON.parse(data)));
        });
        setEnded("done");
      } catch (e) {
        if ((e as Error).name === "AbortError" || (e as { status?: number }).status === 401) return;
        if (ac.signal.aborted) return;
        if (loaded) setEnded((e as Error).message);
        else setError(e as Error);
      }
    })();
    return () => ac.abort();
  }, [id]);

  useEffect(() => {
    const el = pre.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [log]);

  if (error) return <ErrorBox error={error} />;
  if (!d) return <Skeleton rows={3} />;
  const name = project?.name ?? d.project_id;
  if (project) document.title = `${name} deployment · Parcel`;
  const url = safeURL(d.url);
  const form = deployForm(d.status);

  const rollback = async () => {
    if (!(await confirmAction({ title: "Make this version live again?", body: <p>Parcel switches back to this version once it starts.</p>, confirm: "Roll back" }))) return;
    const nd = await api<Deployment>("POST", `/deployments/${d.id}/rollback`);
    toast("Rolling back");
    navigate(`/deployments/${nd.id}`);
  };

  const headline =
    form === "live"
      ? "This version is live."
      : form === "fail"
        ? "This deploy failed."
        : form === "move"
          ? d.status === "queued"
            ? "Waiting for another build to finish."
            : d.status === "building"
              ? "Building the new version. The current one keeps serving."
              : "Starting the new version and checking it answers."
          : d.status === "superseded"
            ? "A newer version replaced this one."
            : "This deploy was cancelled.";

  return (
    <div class="grid max-w-6xl gap-6">
      <nav aria-label="Breadcrumb" class="-mt-2 text-sm text-mute">
        <a href="/apps" class="text-mute">
          Apps
        </a>{" "}
        /{" "}
        <a href={appPath(name)} class="font-semibold text-ink">
          {name}
        </a>{" "}
        / Deployment <span class="font-mono">{d.id}</span>
      </nav>

      <Panel>
        <div class="mb-5 flex flex-wrap items-center gap-x-4 gap-y-2">
          <Status form={form}>{deployWords[d.status]}</Status>
          <p class="text-lg font-semibold">{headline}</p>
          <div class="ml-auto flex gap-2">
            {d.status === "superseded" && !d.artifact_removed && <Button onClick={rollback}>Roll back to this</Button>}
            {d.status === "failed" && project && (
              <>
                <LinkButton href={appPath(name, "settings")}>Change settings</LinkButton>
                {(project.git_url || project.build_type === "image") && (
                  <Button
                    kind="primary"
                    busyText="Starting…"
                    onClick={async () => {
                      const nd = await api<Deployment>("POST", `/projects/${enc(name)}/deployments`);
                      navigate(`/deployments/${nd.id}`);
                    }}
                  >
                    Try again
                  </Button>
                )}
              </>
            )}
            {url && d.status === "ready" && (
              <a href={url} target="_blank" rel="noopener noreferrer" class="inline-flex items-center rounded-md bg-mag px-3.5 py-2 text-sm font-semibold text-white no-underline hover:bg-mag-deep">
                Visit
              </a>
            )}
          </div>
        </div>
        {(inFlight(d) || d.status === "failed" || d.status === "ready") && <RouteLine dep={d} />}
        {d.error && (
          <div class="mt-5 rounded-md border border-fail bg-fail-wash px-4 py-3 text-sm text-fail-ink" role="alert">
            <p class="font-bold">What went wrong</p>
            <p class="mt-0.5 text-ink">{explain(d.error) ?? "The build log below usually shows the cause near its end."}</p>
            <p class="mt-1.5 break-words font-mono text-xs">{d.error}</p>
          </div>
        )}
        <dl class="mt-5 grid gap-x-8 gap-y-2 border-t border-line pt-4 text-sm sm:grid-cols-[auto_1fr_auto_1fr]">
          <dt class="text-mute">Address</dt>
          <dd>{url && d.status === "ready" ? <Ext href={url}>{bare(url)}</Ext> : <span class="text-mute">{d.url ? bare(d.url) : "None"}</span>}</dd>
          <dt class="text-mute">For</dt>
          <dd>{d.preview_key ? `Preview · ${d.preview_key}` : "The live app"}</dd>
          <dt class="text-mute">Source</dt>
          <dd>{sourceWords(d) || "–"}</dd>
          <dt class="text-mute">Started</dt>
          <dd title={when(d.created_at)}>{ago(d.created_at)}</dd>
          {d.build_strategy && (
            <>
              <dt class="text-mute">Built with</dt>
              <dd>{d.build_strategy}</dd>
            </>
          )}
        </dl>
      </Panel>

      <section>
        <SectionTitle>Build log</SectionTitle>
        <pre
          ref={pre}
          onScroll={(e) => {
            const el = e.currentTarget;
            stick.current = el.scrollTop + el.clientHeight >= el.scrollHeight - 30;
          }}
          tabIndex={0}
          aria-label="Build log"
          class="max-h-[60vh] min-h-48 overflow-auto rounded-lg bg-log px-4 py-3 font-mono text-[0.8125rem] leading-relaxed whitespace-pre-wrap break-words text-log-ink"
        >
          {log.length ? log.join("\n") : ended ? "This deploy produced no build output." : "Waiting for output…"}
          {ended && ended !== "done" && `\n\n[The log stopped: ${ended}]`}
        </pre>
      </section>
    </div>
  );
}
