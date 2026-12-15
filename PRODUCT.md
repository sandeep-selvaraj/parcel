# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Stack

The dashboard is being rebuilt with **Astro and Tailwind CSS** (the user's
choice). It compiles to static files that are embedded in the single
`parceld` Go binary with `go:embed`; there is no Node at runtime. The built
output is committed so `go build` works without Node; CI rebuilds it and
checks it is current. The server sends a strict CSP (`default-src 'self'`,
no inline styles or scripts), and the dashboard talks only to Parcel's own
REST API (`/api/v1`) and its server-sent events.

## Users

- **Everyone who deploys on a Parcel server, including non-developers.**
  A developer usually installs Parcel on a Raspberry Pi, mini PC or cheap
  VPS, but the dashboard must also work for people who never touch the CLI
  and don't know Docker, DNS or build tools: they create projects from a
  git URL or image, open previews, add env vars and databases, and fix
  things by clicking.
- **The server owner.** Also manages people, API tokens, alert channels,
  cleanup and updates, and reads the audit log.

## Product Purpose

Parcel is an open-source, self-hosted alternative to Vercel: push or click
to deploy, get HTTPS URLs, preview deployments, instant rollbacks, env
vars, logs, managed databases with backups, metrics and alerts, on
hardware the user owns. Success is someone deploying and keeping an app
healthy without needing to understand what runs underneath.

## Positioning

One small Go binary that is comfortable on a 2 GB Raspberry Pi and still
gives the Vercel-style flow (previews, atomic deploys, rollbacks), where
alternatives like Coolify, Dokploy and CapRover are heavier or skip that
flow.

## Operating Context

- Jobs, all of which matter: deploy and watch builds (new project, deploy
  latest, follow the build log, open the URL); fix things when broken
  (what's failing, logs, metrics, alerts, roll back); configure apps (env
  vars, domains, databases, backups, settings); run the server (people,
  tokens, audit, alert channels, cleanup, updates).
- Deploy sources: CLI upload, GitHub App (push → production, PR → preview),
  a public git URL, or a Docker image.
- Projects have production and preview environments; deployments move
  through queued → building → deploying → ready, or failed, superseded,
  cancelled.
- Hosting modes: public IP with Let's Encrypt, Cloudflare Tunnel for home
  networks, or LAN only.

## Capabilities and Constraints

- Roles: owner and member. Owners alone manage people, alert channels,
  upkeep and the audit log, and delete databases.
- Data available to the UI: projects, deployments and their build logs
  (streamed), runtime logs, env vars (encrypted, revealed on request),
  domains with DNS verification state, databases with credentials, links
  and backups, metrics (CPU, memory, network, disk; host CPU/RAM on Linux
  only), alerts, users, tokens, audit entries, server/update/upkeep status.
- Terminology in use: project, deployment, preview, production, rollback,
  redeploy (restart without rebuild), deploy latest, database (internally
  "service"), alert channel.
- Must keep working on a small Pi: light pages, no heavy client framework
  required at runtime.
- Open decision: whether templates (one-click apps) arrive before 1.0.

## Brand Commitments

- Name: **Parcel**. Plain, friendly product voice: say what happened and
  what to do next, no jargon where a plain word works.

## Evidence on Hand

- The current dashboard (vanilla JS, `internal/web/static/`) and its API
  are the source of features and copy.
- No logo files, screenshots, customers, testimonials or usage numbers
  exist; none may be invented.

## Product Principles

1. **Plain words first.** A non-developer should understand every screen;
   technical detail (IDs, SHAs, ports) is available but secondary.
2. **Always show what's happening and what to do next.** Every state
   (building, failed, empty, waiting for DNS) explains itself and offers
   the next action.
3. **Safe by default.** Destructive or public-facing actions are clear,
   confirmed and reversible where possible (rollback, backups).
4. **Light enough for a Pi.** Fast to load and cheap to run.
5. **One place for everything.** Anything the CLI can do day to day, the
   dashboard can do too.

## Accessibility & Inclusion

Keyboard-operable, readable contrast in light and dark themes, and status
never conveyed by colour alone. No formal standard was named; WCAG 2.2 AA
is the working target.
