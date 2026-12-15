// API shapes the dashboard reads, and the one status vocabulary every
// screen uses: plain words plus a line form (live, move, fail, off).

export type Project = {
  id: string;
  name: string;
  repo_url?: string;
  git_url?: string;
  prod_branch: string;
  root_dir: string;
  build_type: "auto" | "dockerfile" | "image" | "static";
  image?: string;
  port: number;
  build_command?: string;
  output_dir?: string;
  created_at: string;
};

export type DeployStatus = "queued" | "building" | "deploying" | "ready" | "failed" | "superseded" | "cancelled";

export type Deployment = {
  id: string;
  project_id: string;
  environment: "production" | "preview";
  preview_key?: string;
  status: DeployStatus;
  git_sha?: string;
  git_ref?: string;
  pr_number?: number;
  source_kind: "upload" | "git" | "image" | "clone" | "rollback";
  rollback_of?: string;
  url?: string;
  error?: string;
  build_strategy?: string;
  artifact_removed?: boolean;
  created_at: string;
};

export type Link = { service: string; project: string; kind: string; env_prefix: string; scope: string };

export type Service = {
  id: string;
  name: string;
  kind: "postgres" | "mysql" | "redis";
  version: string;
  status: "creating" | "running" | "failed";
  error?: string;
  host: string;
  port: number;
  env_var: string;
  links: Link[];
  backup_interval_hours: number;
  backup_keep: number;
  created_at: string;
};

export type Backup = {
  id: string;
  status: "running" | "done" | "failed";
  trigger: string;
  size_bytes: number;
  remote_key?: string;
  error?: string;
  created_at: string;
};

export type Sample = {
  ts: number;
  cpu: number;
  mem_bytes: number;
  mem_limit: number;
  net_rx: number;
  net_tx: number;
  disk_used: number;
  disk_total: number;
  containers: number;
  restarts: number;
};

export type Summary = {
  host: Sample | null;
  projects: { name: string; sample: Sample }[];
  services: { name: string; kind: string; sample: Sample }[];
};

export type System = {
  version: string;
  update?: { disabled?: boolean; available?: boolean; error?: string; latest?: { version: string; url: string } };
  host?: { NCPU: number; MemTotal: number; ServerVersion: string };
  usage?: Sample;
  tunnel?: { state: string; connections: number; container: string; error?: string; dns_errors?: Record<string, string> };
  upkeep?: { finished_at: string; bytes_reclaimed: number; orphan_volumes?: string[] };
  pruning: boolean;
  email_alerts: boolean;
  sample_seconds: number;
  retention: Record<string, string>;
};

export type Alert = { at: string; level: "critical" | "warning" | "resolved" | "info"; title: string; body?: string; delivered: boolean; error?: string };

export const KINDS: Record<string, string> = { postgres: "PostgreSQL", mysql: "MySQL", redis: "Redis" };

export type Form = "live" | "move" | "fail" | "off";

export const deployForm = (s: DeployStatus): Form =>
  s === "ready" ? "live" : s === "failed" ? "fail" : s === "queued" || s === "building" || s === "deploying" ? "move" : "off";

export const deployWords: Record<DeployStatus, string> = {
  queued: "Waiting to build",
  building: "Building",
  deploying: "Starting",
  ready: "Live",
  failed: "Failed",
  superseded: "Replaced",
  cancelled: "Cancelled",
};

export const inFlight = (d?: Deployment) => !!d && deployForm(d.status) === "move";

export const serviceForm = (s: Service["status"]): Form => (s === "running" ? "live" : s === "failed" ? "fail" : "move");
export const serviceWords: Record<Service["status"], string> = { running: "Running", creating: "Starting up", failed: "Failed to start" };

// AppState sums up a project from its recent production deployments.
export type AppState = { form: Form; sentence: string; live?: Deployment; latest?: Deployment };

export function appState(deps: Deployment[]): AppState {
  const prod = deps.filter((d) => d.environment === "production");
  const latest = prod[0];
  const live = prod.find((d) => d.status === "ready");
  if (!latest) return { form: "off", sentence: "Not deployed yet" };
  if (inFlight(latest)) {
    const step = latest.status === "deploying" ? "starting it" : latest.status === "building" ? "building" : "waiting to build";
    return {
      form: "move",
      latest,
      live,
      sentence: live ? `New version ${step}; the current one keeps serving` : `First version ${step}`,
    };
  }
  if (latest.status === "failed") {
    return {
      form: "fail",
      latest,
      live,
      sentence: live ? "New version failed; the previous one is still live" : "Not running: the last deploy failed",
    };
  }
  if (live) return { form: "live", latest, live, sentence: "Live" };
  return { form: "off", latest, sentence: "Stopped; nothing is running" };
}

export const sourceWords = (d: Deployment) => {
  if (d.rollback_of) return "Rollback";
  const bits = [d.git_ref, short7(d.git_sha), d.pr_number ? `PR #${d.pr_number}` : ""].filter(Boolean);
  if (bits.length) return bits.join(" · ");
  return { image: "Docker image", clone: "Git", git: "GitHub", upload: "Uploaded from the CLI", rollback: "Rollback" }[d.source_kind] || "";
};
const short7 = (s?: string) => (s ? s.slice(0, 7) : "");

// explain turns common deploy failures into plain words and a next step.
// The raw error is still shown underneath for whoever needs it.
export function explain(err?: string): string | undefined {
  if (!err) return undefined;
  const e = err.toLowerCase();
  if (/pull access denied|manifest unknown|manifest for .* not found|repository does not exist/.test(e))
    return "Parcel couldn't download the image. Check the image name and tag are right, and that the image is public.";
  if (/repository not found|authentication required|could not read username/.test(e))
    return "Parcel couldn't get the code. Check the repository address is right and that the repository is public.";
  if (/couldn't find remote ref|remote branch .* not found|unknown revision|no such branch/.test(e))
    return "That branch doesn't exist in the repository. Check the branch name in Settings.";
  if (/health ?check|did not become healthy|never answered|timed out waiting/.test(e))
    return "The app started but never answered. Usually it's listening on a different port than Parcel expects (see Settings), or it crashed on start; the end of the log shows which.";
  if (/oom|out of memory|killed/.test(e)) return "The app ran out of memory. It may need a higher memory limit, or it has a leak.";
  if (/no space left/.test(e)) return "The server's storage is full. Free up space from the Server page, then try again.";
  if (/exited with|exit code|returned a non-zero code|build failed/.test(e))
    return "The build stopped with an error. The last lines of the build log usually say why.";
  return undefined;
}
