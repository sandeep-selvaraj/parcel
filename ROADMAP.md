# Roadmap

The MVP (phases 0–4) is done: CLI and dashboard deploys, GitHub push and
PR previews, rollbacks, static sites, custom domains, managed databases
with backups, metrics, alerts, upkeep, self-update, roles and the audit
log, and Cloudflare Tunnel. This file tracks what comes next.

## Before calling it 1.0

Things the MVP plan asked for that haven't been done outside a laptop yet.

- [ ] **Real hardware run.** `install.sh` on a fresh Raspberry Pi OS (arm64)
      and an Ubuntu VPS: connect the GitHub App, push → production, open a
      PR → preview URL and PR comment, close it → preview removed. Real
      ACME certificates (HTTP-01 and the DNS-01 wildcard).
- [ ] **Resource check.** Idle `parceld` + Caddy under 80 MB RSS on a Pi.
- [ ] **Cloudflare Tunnel against a real account.** So far it's tested
      only against a fake API.
- [ ] **First published release.** goreleaser currently makes drafts; a
      published release is what `install.sh` and `parceld update` download.

## Post-MVP

### Multi-node

Run apps on more than one machine while keeping one control plane.

- `parceld` stays the control plane (API, dashboard, SQLite, Caddy).
  A small `parcel-agent` on each worker runs builds and containers.
- Nodes join over a WireGuard or Tailscale mesh; the agent talks to
  `parceld` over it with a per-node token.
- Placement by labels (`arm64`, `has-gpu`, `big-disk`) and free resources;
  projects can require labels.
- Caddy on the control plane proxies to apps on workers over the mesh.
- Open questions: databases stay pinned to one node (their volume lives
  there); what happens to deploys when a worker goes away.

### Private access and networking

In tunnel mode every app and preview is public to the whole internet.
These would let people choose what's public.

- **Private-only mode with Tailscale.** Parcel joins the Pi to a tailnet
  and serves apps only there (MagicDNS names, Tailscale HTTPS certs), so
  only your own devices can reach them. No domain or open ports needed.
- **Cloudflare Access integration.** In tunnel mode, put a login (email,
  Google, GitHub…) in front of the dashboard/API host, previews, or chosen
  apps, by creating Access applications through the Cloudflare API.
- **Per-app visibility.** Each project (and its previews) is `public`,
  `protected` (Access login) or `private` (tailnet only), set in the
  dashboard. Previews could default to protected.
- **Tunnel transport option.** A setting for cloudflared's protocol
  (`quic` or `http2`) for networks and VPNs that block UDP, plus a clearer
  tunnel health message on the Server page when it can't connect.
- **Docs: running behind a VPN.** The tunnel works when the Pi's own
  traffic goes through a VPN (it only connects outward); note the UDP
  fallback and what a kill switch does to uptime.

### More git hosts

- GitLab and Gitea/Forgejo push-to-deploy and merge-request previews, the
  same way the GitHub App works (webhooks, commit statuses, MR comments).
- Private repositories when deploying by git URL (deploy keys or tokens,
  encrypted like env vars). Today only public repositories can be cloned.

### Cron jobs

- Scheduled commands per project (`0 3 * * *  npm run cleanup`) that run
  in a one-off container from the live deployment's image, with its env
  vars and linked databases.
- Run history and logs in the dashboard; alerts when a job fails.

### Edge-style functions

- Small request handlers without a long-running container, started on
  demand and scaled to zero when idle. Useful on a Pi where RAM is tight.
- Needs a design pass first: runtime choice (containers with fast cold
  starts vs. WebAssembly) and how routing hands requests to them.

### Monorepos

- Several projects from one repository, each with its own root directory.
- Only redeploy a project when files under its root (or listed shared
  paths) changed in the push.

### `parcel.json` project config

- Build type, port, root dir, build command, output dir, health check path,
  resource limits and cron jobs checked into the repo.
- The file wins over dashboard settings when present, and the dashboard
  shows which settings come from it.

### Templates

- One-click apps (Plausible, Uptime Kuma, n8n, Ghost, a Postgres-backed
  starter…) that create the project, its databases and env vars together.
- A simple template format in a public repo so others can add their own.
