package github

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Integration fetches sources for and reports on git deployments. It
// implements deployer.Fetcher and deployer.Notifier.
type Integration struct {
	Client *Client
	// DashboardURL, if set, links commit statuses to the deployment page,
	// e.g. https://parcel.example.com.
	DashboardURL string
	Log          *slog.Logger
}

// Fetch downloads the deployment's commit.
func (g *Integration) Fetch(ctx context.Context, p store.Project, dep store.Deployment, dst string) error {
	return g.Client.DownloadTarball(ctx, p.GitHubInstallationID, dep.Repo, dep.GitSHA, dst)
}

// DeploymentChanged updates the commit status and, for PR previews, the
// PR comment. Failures are logged, never fatal to the deployment.
func (g *Integration) DeploymentChanged(ctx context.Context, p store.Project, dep store.Deployment) {
	if dep.SourceKind != store.SourceGit || dep.Repo == "" || dep.GitSHA == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	state, desc, target := g.describe(dep)
	statusContext := "parcel/" + p.Name
	if dep.PreviewKey != "" {
		statusContext += " (preview)"
	}
	if err := g.Client.SetStatus(ctx, p.GitHubInstallationID, dep.Repo, dep.GitSHA, state, target, desc, statusContext); err != nil {
		g.Log.Warn("github: set commit status", "project", p.Name, "deployment", dep.ID, "err", err)
	}
	if dep.PRNumber > 0 {
		marker := "<!-- parcel:" + p.Name + " -->"
		if err := g.Client.UpsertComment(ctx, p.GitHubInstallationID, dep.Repo, dep.PRNumber, marker, g.comment(p, dep)); err != nil {
			g.Log.Warn("github: update PR comment", "project", p.Name, "deployment", dep.ID, "err", err)
		}
	}
}

func (g *Integration) deploymentPage(dep store.Deployment) string {
	if g.DashboardURL == "" {
		return ""
	}
	return strings.TrimSuffix(g.DashboardURL, "/") + "/deployments/" + dep.ID
}

// describe maps a deployment to a GitHub status state, text and link.
func (g *Integration) describe(dep store.Deployment) (state, desc, target string) {
	switch dep.Status {
	case store.StatusReady:
		return "success", "Deployed to " + strings.TrimPrefix(strings.TrimPrefix(dep.URL, "https://"), "http://"), dep.URL
	case store.StatusFailed:
		return "failure", "Failed: " + dep.Error, g.deploymentPage(dep)
	case store.StatusCancelled:
		return "error", "Cancelled", g.deploymentPage(dep)
	case store.StatusSuperseded:
		return "success", "Replaced by a newer deployment", g.deploymentPage(dep)
	default:
		return "pending", "Building…", g.deploymentPage(dep)
	}
}

func (g *Integration) comment(p store.Project, dep store.Deployment) string {
	var status, preview string
	switch dep.Status {
	case store.StatusReady:
		status, preview = "✅ Ready", fmt.Sprintf("[%s](%s)", strings.TrimPrefix(strings.TrimPrefix(dep.URL, "https://"), "http://"), dep.URL)
	case store.StatusFailed:
		status, preview = "❌ Failed", "—"
	case store.StatusCancelled:
		status, preview = "⏹ Cancelled", "—"
	default:
		status, preview = "🔨 Building", "—"
	}
	inspect := dep.ID
	if page := g.deploymentPage(dep); page != "" {
		inspect = fmt.Sprintf("[%s](%s)", dep.ID, page)
	}
	body := fmt.Sprintf("**Parcel preview for `%s`**\n\n| Status | Preview | Commit | Deployment |\n|---|---|---|---|\n| %s | %s | `%s` | %s |\n",
		p.Name, status, preview, shortSHA(dep.GitSHA), inspect)
	if dep.Status == store.StatusFailed && dep.Error != "" {
		body += "\n> " + strings.ReplaceAll(truncate(dep.Error, 300), "\n", " ") + "\n"
	}
	return body
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
