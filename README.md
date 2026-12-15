<p align="center"><img src="docs/brand/parcelus-wordmark.svg" alt="Parcel" width="220"></p>

<p align="center"><b>Your own Vercel, on your own server.</b><br>Push your code and Parcel puts your app online, on a Raspberry Pi, a spare PC or a cheap cloud server.</p>

## What you get

- **Deploys** from a Dockerfile, a git URL, a Docker image or a static build,
  with zero-downtime swaps and instant rollbacks
- **Preview URLs** per branch or pull request
- **Env vars**, encrypted at rest, and live **logs**
- **Custom domains** with automatic HTTPS, or a Cloudflare Tunnel when the
  machine has no public IP
- **Managed Postgres, MySQL and Redis**, with scheduled and offsite backups
- **Metrics, alerts**, roles and an audit log
- A **dashboard** and a **CLI**

## How it works

- `parceld` is the daemon. It builds apps, runs them in Docker and configures
  Caddy through its admin API. It also serves the dashboard.
- `parcel` is the CLI.

## A quick look

```bash
parcel deploy --project hello          # build and run the current directory
parcel deploy --preview my-branch      # a preview URL
parcel db create hello-db --kind postgres && parcel db link hello-db --project hello
parcel rollback                        # back to the previous deployment, no rebuild
```

## Documentation

| | |
|---|---|
| [How to use](docs/how-to-use.md) | Run it locally, deploy apps and databases, install on a server |
| [Contributing](CONTRIBUTING.md) | Tests, the end-to-end run and working on the dashboard |
| [Roadmap](ROADMAP.md) | What comes after the MVP |
| [Design](DESIGN.md) | The dashboard's design system and logo |
