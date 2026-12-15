// Package deployer runs the deployment pipeline: get an artifact (build an
// image or static site, pull an image, or reuse an old one for a
// rollback), start it, wait until it answers, switch the route to it, then
// retire what it replaced. Traffic only moves once the new version is
// healthy, so a failed deploy never takes the site down.
//
// Deployments are grouped by project, environment and preview key: one
// production group per project, plus one group per preview (a PR or a
// branch). Each group serves its newest ready deployment.
package deployer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/builder"
	"github.com/sandeep-selvaraj/parcel/internal/ids"
	"github.com/sandeep-selvaraj/parcel/internal/logstream"
	"github.com/sandeep-selvaraj/parcel/internal/router"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Options configure a Deployer.
type Options struct {
	SourceDir string // uploaded tarballs: <SourceDir>/<deploymentID>.tar.gz
	BuildDir  string // scratch space for extracted sources
	StaticDir string // static site files: <StaticDir>/<deploymentID>/
	Network   string // docker network for app containers

	AppsDomain string // projects are served at <name>.<AppsDomain>
	URLScheme  string // "https" or "http"
	URLPort    int    // appended to URLs when non-default for the scheme

	// APIHost/APIUpstream, if set, add a route exposing parceld's API.
	APIHost     string
	APIUpstream string

	Concurrency   int           // parallel builds; default 1
	HealthTimeout time.Duration // how long a new container has to answer; default 60s
	DrainDelay    time.Duration // how long a replaced container keeps running; default 10s, <0 for none
	// KeepArtifacts is how many retired deployments per project keep their
	// image or files for rollback; default 5.
	KeepArtifacts int
}

// Fetcher downloads a git deployment's source as a gzipped tarball with
// one top-level folder (GitHub's tarball format).
type Fetcher interface {
	Fetch(ctx context.Context, p store.Project, dep store.Deployment, dst string) error
}

// Cloner fetches a branch of a public git URL as a gzipped tarball with
// one top-level folder, returning the commit SHA.
type Cloner interface {
	Clone(ctx context.Context, repoURL, ref, dst string) (string, error)
}

// Notifier is told about status changes (e.g. to update GitHub).
type Notifier interface {
	DeploymentChanged(ctx context.Context, p store.Project, dep store.Deployment)
}

// Notifiers fans status changes out to several notifiers.
type Notifiers []Notifier

// DeploymentChanged calls every notifier.
func (ns Notifiers) DeploymentChanged(ctx context.Context, p store.Project, dep store.Deployment) {
	for _, n := range ns {
		n.DeploymentChanged(ctx, p, dep)
	}
}

// Deployer owns the deployment queue.
type Deployer struct {
	opts    Options
	store   *store.Store
	box     store.Sealer
	rt      runtime.Runtime
	builder builder.Builder
	router  router.Router
	logs    *logstream.Store
	log     *slog.Logger

	// Optional integrations; set before Start.
	Fetcher  Fetcher
	Cloner   Cloner
	Notifier Notifier
	// LinkedEnv returns KEY=value pairs from linked services (e.g.
	// DATABASE_URL) for a project's environment. Project env vars with
	// the same name win.
	LinkedEnv func(ctx context.Context, projectID, environment string) ([]string, error)

	queue  chan string
	syncMu sync.Mutex // serializes route syncs
	gcMu   sync.Mutex
	wg     sync.WaitGroup

	// freePort is swappable for tests.
	freePort func() (int, error)
}

// New returns a Deployer. Call Start to begin processing.
func New(opts Options, st *store.Store, box store.Sealer, rt runtime.Runtime,
	b builder.Builder, r router.Router, logs *logstream.Store, log *slog.Logger) *Deployer {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 1
	}
	if opts.HealthTimeout <= 0 {
		opts.HealthTimeout = 60 * time.Second
	}
	if opts.DrainDelay < 0 {
		opts.DrainDelay = 0
	} else if opts.DrainDelay == 0 {
		opts.DrainDelay = 10 * time.Second
	}
	if opts.KeepArtifacts <= 0 {
		opts.KeepArtifacts = 5
	}
	if opts.URLScheme == "" {
		opts.URLScheme = "https"
	}
	return &Deployer{
		opts: opts, store: st, box: box, rt: rt, builder: b, router: r, logs: logs, log: log,
		queue:    make(chan string, 256),
		freePort: freeLoopbackPort,
	}
}

// Start fails deployments interrupted by a restart, syncs routes, and
// starts the build workers. Workers stop when ctx is cancelled.
func (d *Deployer) Start(ctx context.Context) error {
	stale, err := d.store.UnfinishedDeployments(ctx)
	if err != nil {
		return err
	}
	for _, dep := range stale {
		d.log.Warn("failing deployment interrupted by restart", "deployment", dep.ID)
		d.setStatus(ctx, dep.ID, store.StatusFailed, "interrupted: parceld restarted during the deployment")
		if w, err := d.logs.Create(dep.ID); err == nil {
			w.Printf("Deployment interrupted because parceld restarted. Deploy again to retry.")
			w.Close()
		}
	}
	if err := d.Sync(ctx); err != nil {
		// Caddy may not be up yet; the next deploy will sync again.
		d.log.Warn("initial route sync failed", "err", err)
	}
	for i := 0; i < d.opts.Concurrency; i++ {
		d.wg.Add(1)
		go d.worker(ctx)
	}
	return nil
}

// Wait blocks until workers and pending container retirements finish.
func (d *Deployer) Wait() { d.wg.Wait() }

// Enqueue schedules a queued deployment for processing.
func (d *Deployer) Enqueue(id string) error {
	select {
	case d.queue <- id:
		return nil
	default:
		return errors.New("deployment queue is full; try again shortly")
	}
}

func (d *Deployer) worker(ctx context.Context) {
	defer d.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-d.queue:
			d.process(ctx, id)
		}
	}
}

// ---- hosts and URLs ----

// Host returns the hostname a deployment group is served at:
// <project>.<domain> for production, <project>--<key>.<domain> for previews.
func (d *Deployer) Host(projectName, previewKey string) string {
	if previewKey != "" {
		return projectName + "--" + previewKey + "." + d.opts.AppsDomain
	}
	return projectName + "." + d.opts.AppsDomain
}

// URL returns the public URL for a host.
func (d *Deployer) URL(host string) string {
	u := d.opts.URLScheme + "://" + host
	def := 443
	if d.opts.URLScheme == "http" {
		def = 80
	}
	if d.opts.URLPort != 0 && d.opts.URLPort != def {
		u += ":" + strconv.Itoa(d.opts.URLPort)
	}
	return u
}

// AppsDomain returns the base domain apps are served under.
func (d *Deployer) AppsDomain() string { return d.opts.AppsDomain }

// APIHost returns the host the API is exposed on through Caddy, if any.
func (d *Deployer) APIHost() string { return d.opts.APIHost }

// ---- routing ----

type groupKey struct{ project, env, preview string }

// Sync pushes routes for every deployment group's newest ready deployment
// (plus verified custom domains for production) to the router.
func (d *Deployer) Sync(ctx context.Context) error {
	d.syncMu.Lock()
	defer d.syncMu.Unlock()

	active, err := d.store.ActiveDeployments(ctx)
	if err != nil {
		return err
	}
	newest := map[groupKey]store.Deployment{}
	for _, dep := range active { // ordered oldest first, so newest wins
		if dep.HostPort > 0 || dep.StaticRoot != "" {
			newest[groupKey{dep.ProjectID, dep.Environment, dep.PreviewKey}] = dep
		}
	}
	domains, err := d.store.ListDomains(ctx, "")
	if err != nil {
		return err
	}
	custom := map[string][]string{} // project ID -> verified hostnames
	for _, dom := range domains {
		if dom.Verified {
			custom[dom.ProjectID] = append(custom[dom.ProjectID], dom.Hostname)
		}
	}

	var routes []router.Route
	seen := map[string]bool{}
	add := func(r router.Route) {
		if seen[r.Host] {
			d.log.Warn("skipping duplicate route", "host", r.Host)
			return
		}
		seen[r.Host] = true
		routes = append(routes, r)
	}
	if d.opts.APIHost != "" {
		add(router.Route{Host: d.opts.APIHost, Upstream: d.opts.APIUpstream, Stream: true})
	}
	keys := make([]groupKey, 0, len(newest))
	for k := range newest {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { // deterministic: production before previews
		a, b := keys[i], keys[j]
		if a.project != b.project {
			return a.project < b.project
		}
		if a.env != b.env {
			return a.env == store.EnvProduction
		}
		return a.preview < b.preview
	})
	for _, k := range keys {
		dep := newest[k]
		p, err := d.store.GetProject(ctx, dep.ProjectID)
		if err != nil {
			return err
		}
		hosts := []string{d.Host(p.Name, dep.PreviewKey)}
		if dep.Environment == store.EnvProduction {
			hosts = append(hosts, custom[p.ID]...)
		}
		for _, h := range hosts {
			r := router.Route{Host: h}
			if dep.StaticRoot != "" {
				r.Root = dep.StaticRoot
				r.SPA = !fileExists(filepath.Join(dep.StaticRoot, "404.html"))
			} else {
				r.Upstream = "127.0.0.1:" + strconv.Itoa(dep.HostPort)
			}
			add(r)
		}
	}
	return d.router.Apply(ctx, routes)
}

// ---- pipeline ----

// process runs one deployment end to end. The outcome is recorded on the
// deployment and in its log.
func (d *Deployer) process(ctx context.Context, id string) {
	logw, err := d.logs.Create(id)
	if err != nil {
		d.log.Error("open build log", "deployment", id, "err", err)
		d.setStatus(ctx, id, store.StatusFailed, "open build log: "+err.Error())
		return
	}
	defer logw.Close()

	start := time.Now()
	if err := d.run(ctx, id, logw); err != nil {
		bg := context.WithoutCancel(ctx)
		if ctx.Err() != nil {
			err = errors.New("interrupted: parceld is shutting down")
		}
		if errors.Is(err, errCancelled) {
			logw.Printf("Deployment cancelled")
		} else {
			logw.Printf("Deployment failed: %v", err)
			d.setStatus(bg, id, store.StatusFailed, err.Error())
			d.log.Warn("deployment failed", "deployment", id, "err", err)
		}
		_ = os.Remove(d.sourcePath(id))
		d.notify(bg, id)
		return
	}
	logw.Printf("Deployment ready in %s", time.Since(start).Round(100*time.Millisecond))
}

var errCancelled = errors.New("deployment cancelled")

// setStatus records a status (and error), never overwriting a cancellation.
func (d *Deployer) setStatus(ctx context.Context, id, status, errMsg string) {
	cur, err := d.store.GetDeployment(ctx, id)
	if err == nil && cur.Status == store.StatusCancelled {
		return
	}
	u := store.DeploymentUpdate{Status: &status}
	if errMsg != "" {
		u.Error = &errMsg
	}
	if err := d.store.UpdateDeployment(ctx, id, u); err != nil {
		d.log.Error("update deployment status", "deployment", id, "err", err)
	}
}

func (d *Deployer) notify(ctx context.Context, id string) {
	if d.Notifier == nil {
		return
	}
	dep, err := d.store.GetDeployment(ctx, id)
	if err != nil {
		return
	}
	p, err := d.store.GetProject(ctx, dep.ProjectID)
	if err != nil {
		return
	}
	d.Notifier.DeploymentChanged(ctx, p, dep)
}

// artifact is what a deployment runs.
type artifact struct {
	image      string // container image, or
	staticRoot string // directory of static files
	strategy   string
}

func (d *Deployer) run(ctx context.Context, id string, logw *logstream.Writer) error {
	dep, err := d.store.GetDeployment(ctx, id)
	if err != nil {
		return err
	}
	if dep.Status == store.StatusCancelled {
		return errCancelled
	}
	if dep.Status != store.StatusQueued {
		return fmt.Errorf("deployment is %s, not queued", dep.Status)
	}
	p, err := d.store.GetProject(ctx, dep.ProjectID)
	if err != nil {
		return err
	}
	if err := d.store.UpdateDeployment(ctx, id, store.DeploymentUpdate{Status: store.Ptr(store.StatusBuilding)}); err != nil {
		return err
	}
	d.notify(ctx, id)
	where := dep.Environment
	if dep.PreviewKey != "" {
		where += " " + dep.PreviewKey
	}
	logw.Printf("Deploying %s (%s, %s)", p.Name, id, where)

	// 1. Get something to run.
	art, err := d.artifact(ctx, p, dep, logw)
	if err != nil {
		return err
	}
	if err := d.store.UpdateDeployment(ctx, id, store.DeploymentUpdate{
		Status: store.Ptr(store.StatusDeploying), Image: nonEmpty(art.image),
		StaticRoot: nonEmpty(art.staticRoot), BuildStrategy: &art.strategy,
	}); err != nil {
		return err
	}

	// 2. Start it (containers only) and wait until it answers.
	var containerID string
	var hostPort int
	cleanup := func() {}
	if art.image != "" {
		containerID, hostPort, err = d.startAndCheck(ctx, p, dep, art, logw)
		if err != nil {
			return err
		}
		cleanup = func() { _ = d.rt.RemoveContainer(context.WithoutCancel(ctx), containerID) }
	}

	// 3. Switch traffic: mark ready, then sync (newest ready wins). A
	// preview closed meanwhile cancels the deployment; don't go live.
	if cur, err := d.store.GetDeployment(ctx, id); err == nil && cur.Status == store.StatusCancelled {
		cleanup()
		return errCancelled
	}
	url := d.URL(d.Host(p.Name, dep.PreviewKey))
	if err := d.store.UpdateDeployment(ctx, id, store.DeploymentUpdate{
		Status: store.Ptr(store.StatusReady), ContainerID: nonEmpty(containerID), HostPort: nonZero(hostPort), URL: &url,
	}); err != nil {
		cleanup()
		return err
	}
	if err := d.Sync(ctx); err != nil {
		// Roll back so routing keeps pointing at the previous deployment.
		d.setStatus(context.WithoutCancel(ctx), id, store.StatusFailed, "")
		cleanup()
		if serr := d.Sync(context.WithoutCancel(ctx)); serr != nil {
			d.log.Error("route rollback failed", "err", serr)
		}
		return fmt.Errorf("update routes: %w", err)
	}
	logw.Printf("Live at %s", url)
	d.notify(ctx, id)

	// 4. Retire what it replaced, and clean up old artifacts.
	d.retire(ctx, p, dep, id, logw)
	_ = os.Remove(d.sourcePath(id))
	d.collectGarbage(ctx, p)
	return nil
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonZero(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

func (d *Deployer) sourcePath(id string) string {
	return filepath.Join(d.opts.SourceDir, id+".tar.gz")
}

func (d *Deployer) staticPath(id string) string {
	return filepath.Join(d.opts.StaticDir, id)
}

func (d *Deployer) artifact(ctx context.Context, p store.Project, dep store.Deployment, logw *logstream.Writer) (artifact, error) {
	// Rollbacks reuse the target's artifact.
	if dep.SourceKind == store.SourceRollback {
		src, err := d.store.GetDeployment(ctx, dep.RollbackOf)
		if err != nil {
			return artifact{}, fmt.Errorf("rollback target: %w", err)
		}
		if !src.HasArtifact() {
			return artifact{}, fmt.Errorf("deployment %s's build was cleaned up; it can't be rolled back to", src.ID)
		}
		logw.Printf("Reusing the build of %s (no rebuild)", src.ID)
		if src.StaticRoot != "" {
			dst := d.staticPath(dep.ID)
			if err := copyDir(src.StaticRoot, dst); err != nil {
				return artifact{}, fmt.Errorf("copy static files: %w", err)
			}
			return artifact{staticRoot: dst, strategy: src.BuildStrategy}, nil
		}
		return artifact{image: src.Image, strategy: src.BuildStrategy}, nil
	}

	if p.BuildType == store.BuildImage {
		if p.Image == "" {
			return artifact{}, errors.New("project build type is image but no image is set")
		}
		logw.Printf("Pulling %s", p.Image)
		if err := d.rt.PullImage(ctx, p.Image); err != nil {
			return artifact{}, err
		}
		return artifact{image: p.Image, strategy: store.BuildImage}, nil
	}

	// Everything else builds from source.
	strip := 0
	if dep.SourceKind == store.SourceGit {
		if d.Fetcher == nil {
			return artifact{}, errors.New("git deployments need the GitHub integration configured")
		}
		logw.Printf("Fetching %s@%s", dep.Repo, shortSHA(dep.GitSHA))
		if err := d.Fetcher.Fetch(ctx, p, dep, d.sourcePath(dep.ID)); err != nil {
			return artifact{}, fmt.Errorf("fetch source: %w", err)
		}
		strip = 1
	}
	if dep.SourceKind == store.SourceClone {
		if d.Cloner == nil || p.GitURL == "" {
			return artifact{}, errors.New("this project has no git URL to clone")
		}
		ref := dep.GitRef
		if ref == "" {
			ref = p.ProdBranch
		}
		logw.Printf("Cloning %s (branch %s)", p.GitURL, ref)
		sha, err := d.Cloner.Clone(ctx, p.GitURL, ref, d.sourcePath(dep.ID))
		if err != nil {
			return artifact{}, fmt.Errorf("clone: %w", err)
		}
		logw.Printf("Checked out commit %s", shortSHA(sha))
		if err := d.store.UpdateDeployment(ctx, dep.ID, store.DeploymentUpdate{GitSHA: &sha}); err != nil {
			return artifact{}, err
		}
		strip = 1
	}
	work := filepath.Join(d.opts.BuildDir, dep.ID)
	defer os.RemoveAll(work)

	if p.BuildType == store.BuildStatic {
		out := d.staticPath(dep.ID)
		res, err := d.builder.BuildStatic(ctx, builder.StaticRequest{
			Source: d.sourcePath(dep.ID), WorkDir: work, RootDir: p.RootDir, StripComponents: strip,
			OutDir: out, BuildCommand: p.BuildCommand, OutputDir: p.OutputDir, Log: logw,
		})
		if err != nil {
			os.RemoveAll(out)
			return artifact{}, err
		}
		return artifact{staticRoot: out, strategy: res.Strategy}, nil
	}

	tag := "parcel/" + p.Name + ":" + ids.Short(dep.ID)
	res, err := d.builder.Build(ctx, builder.Request{
		Source: d.sourcePath(dep.ID), WorkDir: work, RootDir: p.RootDir, StripComponents: strip,
		Strategy: p.BuildType, // "auto" and "dockerfile" map onto builder strategies
		Tag:      tag, Log: logw,
	})
	if err != nil {
		return artifact{}, err
	}
	return artifact{image: tag, strategy: res.Strategy}, nil
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// startAndCheck runs the artifact's container and waits until it answers.
func (d *Deployer) startAndCheck(ctx context.Context, p store.Project, dep store.Deployment, art artifact, logw *logstream.Writer) (string, int, error) {
	port, err := d.containerPort(ctx, p, art, logw)
	if err != nil {
		return "", 0, err
	}
	env, err := d.containerEnv(ctx, p, dep, port)
	if err != nil {
		return "", 0, err
	}
	spec := runtime.ContainerSpec{
		Name:          "parcel-" + p.Name + "-" + ids.Short(dep.ID),
		Image:         art.image,
		Env:           env,
		Network:       d.opts.Network,
		ContainerPort: port,
		Labels: map[string]string{
			runtime.LabelProject:    p.ID,
			runtime.LabelDeployment: dep.ID,
		},
	}
	if p.MemoryLimitMB != nil {
		spec.MemoryBytes = int64(*p.MemoryLimitMB) << 20
	}
	if p.CPULimit != nil {
		spec.NanoCPUs = int64(*p.CPULimit * 1e9)
	}
	containerID, hostPort, err := d.startContainer(ctx, spec, logw)
	if err != nil {
		return "", 0, err
	}
	logw.Printf("Waiting up to %s for the app to respond", d.opts.HealthTimeout)
	if err := d.waitHealthy(ctx, containerID, hostPort); err != nil {
		d.copyContainerLogs(ctx, containerID, logw)
		_ = d.rt.RemoveContainer(context.WithoutCancel(ctx), containerID)
		return "", 0, err
	}
	return containerID, hostPort, nil
}

// startContainer runs spec on a free loopback port. The port is picked
// before Docker binds it, so retry if something grabbed it in between.
func (d *Deployer) startContainer(ctx context.Context, spec runtime.ContainerSpec, logw *logstream.Writer) (string, int, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		hostPort, err := d.freePort()
		if err != nil {
			return "", 0, fmt.Errorf("allocate host port: %w", err)
		}
		spec.HostPort = hostPort
		logw.Printf("Starting container (port %d -> 127.0.0.1:%d)", spec.ContainerPort, hostPort)
		id, err := d.rt.RunContainer(ctx, spec)
		if err == nil {
			return id, hostPort, nil
		}
		lastErr = err
		msg := err.Error()
		if !strings.Contains(msg, "port is already allocated") && !strings.Contains(msg, "address already in use") {
			break
		}
	}
	return "", 0, lastErr
}

// containerPort decides which port the app listens on. A Dockerfile that
// EXPOSEs exactly one port wins (e.g. nginx on 80); otherwise the project
// port is used and passed in $PORT, which Railpack-built apps honour.
func (d *Deployer) containerPort(ctx context.Context, p store.Project, art artifact, logw io.Writer) (int, error) {
	if art.strategy == builder.StrategyRailpack {
		return p.Port, nil
	}
	ports, err := d.rt.ImageExposedPorts(ctx, art.image)
	if err != nil {
		return 0, fmt.Errorf("inspect image: %w", err)
	}
	if len(ports) == 1 {
		if ports[0] != p.Port {
			fmt.Fprintf(logw, "==> Image exposes port %d; using it\n", ports[0])
		}
		return ports[0], nil
	}
	return p.Port, nil
}

func (d *Deployer) containerEnv(ctx context.Context, p store.Project, dep store.Deployment, port int) ([]string, error) {
	vars, err := d.store.ListEnvVars(ctx, d.box, p.ID, dep.Environment)
	if err != nil {
		return nil, err
	}
	env := []string{
		"PORT=" + strconv.Itoa(port),
		"PARCEL=1",
		"PARCEL_ENV=" + dep.Environment,
		"PARCEL_PROJECT=" + p.Name,
		"PARCEL_DEPLOYMENT_ID=" + dep.ID,
		"PARCEL_URL=" + d.URL(d.Host(p.Name, dep.PreviewKey)),
	}
	if dep.GitSHA != "" {
		env = append(env, "PARCEL_GIT_SHA="+dep.GitSHA)
	}
	if dep.GitRef != "" {
		env = append(env, "PARCEL_GIT_REF="+dep.GitRef)
	}
	if d.LinkedEnv != nil {
		linked, err := d.LinkedEnv(ctx, p.ID, dep.Environment)
		if err != nil {
			return nil, fmt.Errorf("linked services: %w", err)
		}
		env = append(env, linked...)
	}
	for _, v := range vars { // user values override the defaults above
		env = append(env, v.Key+"="+v.Value)
	}
	return dedupeEnv(env), nil
}

// dedupeEnv keeps the last value for each key, in first-seen order.
func dedupeEnv(env []string) []string {
	idx := map[string]int{}
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if i, ok := idx[k]; ok {
			out[i] = kv
			continue
		}
		idx[k] = len(out)
		out = append(out, kv)
	}
	return out
}

var healthClient = &http.Client{
	Timeout: 3 * time.Second,
	// A redirect (e.g. to /login) proves the app is up; don't follow it.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// waitHealthy polls until the app returns any non-5xx response, the
// container exits or crash-loops, or the timeout passes.
func (d *Deployer) waitHealthy(ctx context.Context, containerID string, hostPort int) error {
	ctx, cancel := context.WithTimeout(ctx, d.opts.HealthTimeout)
	defer cancel()
	url := "http://127.0.0.1:" + strconv.Itoa(hostPort) + "/"
	var last string
	for {
		info, err := d.rt.InspectContainer(ctx, containerID)
		if err == nil && (info.RestartCount > 0 || info.State == "restarting") {
			// The restart policy hides crashes as "running"; don't wait out
			// the whole timeout for an app that keeps dying.
			return errors.New("app keeps crashing on startup; see its output above")
		}
		if err == nil && !info.Running {
			return fmt.Errorf("container exited during startup (state: %s); see its output above", info.State)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := healthClient.Do(req)
		if err == nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
			last = "HTTP " + strconv.Itoa(resp.StatusCode)
		} else {
			last = "no response"
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("app did not respond healthily within %s (last result: %s). "+
					"Make sure it listens on 0.0.0.0 and the port in $PORT", d.opts.HealthTimeout, last)
			}
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (d *Deployer) copyContainerLogs(ctx context.Context, containerID string, w io.Writer) {
	rc, err := d.rt.ContainerLogs(context.WithoutCancel(ctx), containerID, false, 100)
	if err != nil {
		return
	}
	defer rc.Close()
	fmt.Fprintln(w, "==> Last container output:")
	sc := bufio.NewScanner(rc)
	for sc.Scan() {
		fmt.Fprintln(w, "    "+sc.Text())
	}
}

// retire supersedes the other ready deployments in the new deployment's
// group and stops their containers after the drain delay, so in-flight
// requests finish. Images and static files are kept for rollbacks.
func (d *Deployer) retire(ctx context.Context, p store.Project, dep store.Deployment, keepID string, logw io.Writer) {
	active, err := d.store.ActiveIn(ctx, p.ID, dep.Environment, dep.PreviewKey)
	if err != nil {
		d.log.Error("list active deployments", "err", err)
		return
	}
	for _, old := range active {
		if old.ID == keepID {
			continue
		}
		if err := d.store.UpdateDeployment(ctx, old.ID, store.DeploymentUpdate{
			Status: store.Ptr(store.StatusSuperseded),
		}); err != nil {
			d.log.Error("supersede deployment", "deployment", old.ID, "err", err)
			continue
		}
		fmt.Fprintf(logw, "==> Retiring previous deployment %s\n", old.ID)
		d.stopLater(old.ProjectID, old.ContainerID, d.opts.DrainDelay)
	}
}

// stopLater stops and removes a container after delay, in the background.
// Once the container is gone, garbage collection runs again: Docker won't
// delete an image while any container (even a stopped one) references it,
// so a collection that ran during the drain may have skipped it.
func (d *Deployer) stopLater(projectID, containerID string, delay time.Duration) {
	if containerID == "" {
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		// Drain even if parceld is shutting down; a short wait is fine.
		time.Sleep(delay)
		bg := context.Background()
		if err := d.rt.StopContainer(bg, containerID, 10); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			d.log.Warn("stop old container", "container", containerID, "err", err)
		}
		if err := d.rt.RemoveContainer(bg, containerID); err != nil {
			d.log.Warn("remove old container", "container", containerID, "err", err)
			return
		}
		d.collectGarbage(bg, store.Project{ID: projectID})
	}()
}

// ---- rollback and previews ----

// Rollback queues a new deployment that serves target's artifact in
// target's group, without rebuilding.
func (d *Deployer) Rollback(ctx context.Context, targetID string) (store.Deployment, error) {
	target, err := d.store.GetDeployment(ctx, targetID)
	if err != nil {
		return store.Deployment{}, err
	}
	switch {
	case target.Status == store.StatusReady:
		return store.Deployment{}, fmt.Errorf("%s is already live", target.ID)
	case target.Status != store.StatusSuperseded:
		return store.Deployment{}, fmt.Errorf("only previously live deployments can be rolled back to; %s is %s",
			target.ID, target.Status)
	case !target.HasArtifact():
		return store.Deployment{}, fmt.Errorf("%s's build was cleaned up (only the last %d are kept)",
			target.ID, d.opts.KeepArtifacts)
	}
	dep, err := d.store.CreateDeployment(ctx, store.Deployment{
		ProjectID: target.ProjectID, Environment: target.Environment, PreviewKey: target.PreviewKey,
		PRNumber: target.PRNumber, SourceKind: store.SourceRollback, RollbackOf: target.ID,
		GitSHA: target.GitSHA, GitRef: target.GitRef, Repo: target.Repo,
	})
	if err != nil {
		return store.Deployment{}, err
	}
	if err := d.Enqueue(dep.ID); err != nil {
		d.setStatus(ctx, dep.ID, store.StatusFailed, err.Error())
		return store.Deployment{}, err
	}
	return dep, nil
}

// Redeploy restarts what is live (production, or the preview previewKey)
// from its existing build, picking up changed env vars and linked
// services without rebuilding.
func (d *Deployer) Redeploy(ctx context.Context, projectID, previewKey string) (store.Deployment, error) {
	env := store.EnvProduction
	if previewKey != "" {
		env = store.EnvPreview
	}
	live, err := d.store.ActiveIn(ctx, projectID, env, previewKey)
	if err != nil {
		return store.Deployment{}, err
	}
	if len(live) == 0 {
		return store.Deployment{}, fmt.Errorf("%w: nothing is live to redeploy; deploy first", store.ErrNotFound)
	}
	cur := live[len(live)-1]
	if !cur.HasArtifact() {
		return store.Deployment{}, fmt.Errorf("%s's build is gone; deploy again", cur.ID)
	}
	dep, err := d.store.CreateDeployment(ctx, store.Deployment{
		ProjectID: cur.ProjectID, Environment: cur.Environment, PreviewKey: cur.PreviewKey,
		PRNumber: cur.PRNumber, SourceKind: store.SourceRollback, RollbackOf: cur.ID,
		GitSHA: cur.GitSHA, GitRef: cur.GitRef, Repo: cur.Repo,
	})
	if err != nil {
		return store.Deployment{}, err
	}
	if err := d.Enqueue(dep.ID); err != nil {
		d.setStatus(ctx, dep.ID, store.StatusFailed, err.Error())
		return store.Deployment{}, err
	}
	return dep, nil
}

// TeardownPreview takes a preview offline: its live deployment is retired
// and any queued or running deployments for it are cancelled. It returns
// how many deployments were affected.
func (d *Deployer) TeardownPreview(ctx context.Context, projectID, previewKey string) (int, error) {
	if previewKey == "" {
		return 0, errors.New("preview key required")
	}
	deps, err := d.store.ListDeployments(ctx, projectID, 1000)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, dep := range deps {
		if dep.PreviewKey != previewKey {
			continue
		}
		switch dep.Status {
		case store.StatusReady:
			if err := d.store.UpdateDeployment(ctx, dep.ID, store.DeploymentUpdate{Status: store.Ptr(store.StatusSuperseded)}); err != nil {
				return n, err
			}
			d.stopLater(projectID, dep.ContainerID, 0)
			n++
		case store.StatusQueued, store.StatusBuilding, store.StatusDeploying:
			if err := d.store.UpdateDeployment(ctx, dep.ID, store.DeploymentUpdate{
				Status: store.Ptr(store.StatusCancelled), Error: store.Ptr("preview closed"),
			}); err != nil {
				return n, err
			}
			n++
		}
	}
	if n > 0 {
		if err := d.Sync(ctx); err != nil {
			return n, err
		}
	}
	return n, nil
}

// ---- garbage collection ----

// collectGarbage removes images and static files of retired deployments,
// keeping the newest KeepArtifacts previously-live ones for rollback.
// Failed and cancelled deployments' artifacts are always removed. An image
// still used by a live deployment (e.g. via a rollback) is never removed.
func (d *Deployer) collectGarbage(ctx context.Context, p store.Project) {
	// Images still referenced by a draining container fail to delete; that
	// is expected and retried after the drain, so it's logged at debug.
	d.gcMu.Lock()
	defer d.gcMu.Unlock()

	retired, err := d.store.RetiredWithArtifacts(ctx, p.ID)
	if err != nil {
		d.log.Error("list retired deployments", "err", err)
		return
	}
	active, err := d.store.ActiveDeployments(ctx)
	if err != nil {
		d.log.Error("list active deployments", "err", err)
		return
	}
	liveImages := map[string]bool{}
	for _, a := range active {
		liveImages[a.Image] = true
	}

	kept := 0
	for _, dep := range retired {
		if dep.Status == store.StatusSuperseded && kept < d.opts.KeepArtifacts {
			kept++
			continue
		}
		if dep.StaticRoot != "" {
			if within(d.opts.StaticDir, dep.StaticRoot) {
				if err := os.RemoveAll(dep.StaticRoot); err != nil {
					d.log.Warn("remove static files", "deployment", dep.ID, "err", err)
					continue
				}
			}
		} else if strings.HasPrefix(dep.Image, "parcel/") {
			// Only images Parcel built; never a user's base image.
			if liveImages[dep.Image] {
				continue
			}
			if err := d.rt.RemoveImage(ctx, dep.Image); err != nil {
				level := slog.LevelWarn
				if strings.Contains(err.Error(), " 409") { // still referenced
					level = slog.LevelDebug
				}
				d.log.Log(ctx, level, "remove image (will retry)", "image", dep.Image, "err", err)
				continue
			}
		}
		if err := d.store.UpdateDeployment(ctx, dep.ID, store.DeploymentUpdate{ArtifactRemoved: true}); err != nil {
			d.log.Error("mark artifact removed", "deployment", dep.ID, "err", err)
		}
	}
}

// within reports whether p is strictly inside dir.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// copyDir copies a static site directory (regular files and dirs only).
func copyDir(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

// freeLoopbackPort asks the kernel for an unused 127.0.0.1 port.
func freeLoopbackPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
