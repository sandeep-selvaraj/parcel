// Package deployer runs the deployment pipeline: build an image, start a
// container, wait until it answers HTTP, switch the route to it, then
// retire the container it replaced. Traffic only moves once the new
// container is healthy, so a failed deploy never takes the site down.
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

	"github.com/parcelhq/parcel/internal/builder"
	"github.com/parcelhq/parcel/internal/ids"
	"github.com/parcelhq/parcel/internal/logstream"
	"github.com/parcelhq/parcel/internal/router"
	"github.com/parcelhq/parcel/internal/runtime"
	"github.com/parcelhq/parcel/internal/store"
)

// Options configure a Deployer.
type Options struct {
	SourceDir string // uploaded tarballs: <SourceDir>/<deploymentID>.tar.gz
	BuildDir  string // scratch space for extracted sources
	Network   string // docker network for app containers

	AppsDomain string // projects are served at <name>.<AppsDomain>
	URLScheme  string // "https" or "http"
	URLPort    int    // appended to URLs when non-default for the scheme

	// APIHost/APIUpstream, if set, add a route exposing parceld's API.
	APIHost     string
	APIUpstream string

	Concurrency   int           // parallel builds; default 1
	HealthTimeout time.Duration // how long a new container has to answer; default 60s
	DrainDelay    time.Duration // how long the old container keeps running after the switch; default 10s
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

	queue  chan string
	syncMu sync.Mutex // serializes route syncs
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
		_ = d.store.UpdateDeployment(ctx, dep.ID, store.DeploymentUpdate{
			Status: store.Ptr(store.StatusFailed),
			Error:  store.Ptr("interrupted: parceld restarted during the deployment"),
		})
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

// Wait blocks until workers have exited after ctx cancellation.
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

// Host returns the hostname a project's production deployment is served at.
func (d *Deployer) Host(projectName string) string {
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

// Sync pushes routes for every ready deployment to the router. When a
// project briefly has two ready deployments (mid-switch), the newest wins.
func (d *Deployer) Sync(ctx context.Context) error {
	d.syncMu.Lock()
	defer d.syncMu.Unlock()

	active, err := d.store.ActiveDeployments(ctx)
	if err != nil {
		return err
	}
	newest := map[string]store.Deployment{} // project ID -> deployment
	for _, dep := range active {            // ordered oldest first
		if dep.Environment == store.EnvProduction && dep.HostPort > 0 {
			newest[dep.ProjectID] = dep
		}
	}
	var routes []router.Route
	for projectID, dep := range newest {
		p, err := d.store.GetProject(ctx, projectID)
		if err != nil {
			return err
		}
		routes = append(routes, router.Route{
			Host:     d.Host(p.Name),
			Upstream: "127.0.0.1:" + strconv.Itoa(dep.HostPort),
		})
	}
	if d.opts.APIHost != "" {
		routes = append(routes, router.Route{Host: d.opts.APIHost, Upstream: d.opts.APIUpstream, Stream: true})
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].Host < routes[j].Host })
	return d.router.Apply(ctx, routes)
}

// process runs one deployment end to end. It never returns an error: the
// outcome is recorded on the deployment and in its log.
func (d *Deployer) process(ctx context.Context, id string) {
	logw, err := d.logs.Create(id)
	if err != nil {
		d.log.Error("open build log", "deployment", id, "err", err)
		d.fail(ctx, id, fmt.Errorf("open build log: %w", err))
		return
	}
	defer logw.Close()

	start := time.Now()
	if err := d.run(ctx, id, logw); err != nil {
		if ctx.Err() != nil {
			err = errors.New("interrupted: parceld is shutting down")
		}
		logw.Printf("Deployment failed: %v", err)
		d.fail(context.WithoutCancel(ctx), id, err)
		d.log.Warn("deployment failed", "deployment", id, "err", err)
		return
	}
	logw.Printf("Deployment ready in %s", time.Since(start).Round(100*time.Millisecond))
}

func (d *Deployer) fail(ctx context.Context, id string, cause error) {
	if err := d.store.UpdateDeployment(ctx, id, store.DeploymentUpdate{
		Status: store.Ptr(store.StatusFailed),
		Error:  store.Ptr(cause.Error()),
	}); err != nil {
		d.log.Error("record deployment failure", "deployment", id, "err", err)
	}
}

func (d *Deployer) run(ctx context.Context, id string, logw *logstream.Writer) error {
	dep, err := d.store.GetDeployment(ctx, id)
	if err != nil {
		return err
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
	logw.Printf("Deploying %s (%s, %s)", p.Name, id, dep.Environment)

	// 1. Get an image.
	image, strategy, err := d.buildImage(ctx, p, dep, logw)
	if err != nil {
		return err
	}
	if err := d.store.UpdateDeployment(ctx, id, store.DeploymentUpdate{
		Status: store.Ptr(store.StatusDeploying), Image: &image, BuildStrategy: &strategy,
	}); err != nil {
		return err
	}

	// 2. Start a container.
	port, err := d.containerPort(ctx, p, image, strategy, logw)
	if err != nil {
		return err
	}
	env, err := d.containerEnv(ctx, p, dep, port)
	if err != nil {
		return err
	}
	spec := runtime.ContainerSpec{
		Name:          "parcel-" + p.Name + "-" + ids.Short(id),
		Image:         image,
		Env:           env,
		Network:       d.opts.Network,
		ContainerPort: port,
		Labels: map[string]string{
			runtime.LabelProject:    p.ID,
			runtime.LabelDeployment: id,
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
		return err
	}
	cleanup := func() {
		_ = d.rt.RemoveContainer(context.WithoutCancel(ctx), containerID)
	}

	// 3. Wait until it answers HTTP.
	logw.Printf("Waiting up to %s for the app to respond", d.opts.HealthTimeout)
	if err := d.waitHealthy(ctx, containerID, hostPort); err != nil {
		d.copyContainerLogs(ctx, containerID, logw)
		cleanup()
		return err
	}

	// 4. Switch traffic: mark ready, then sync (newest ready wins).
	url := d.URL(d.Host(p.Name))
	if err := d.store.UpdateDeployment(ctx, id, store.DeploymentUpdate{
		Status: store.Ptr(store.StatusReady), ContainerID: &containerID, HostPort: &hostPort, URL: &url,
	}); err != nil {
		cleanup()
		return err
	}
	if err := d.Sync(ctx); err != nil {
		// Roll back so routing keeps pointing at the previous deployment.
		_ = d.store.UpdateDeployment(context.WithoutCancel(ctx), id,
			store.DeploymentUpdate{Status: store.Ptr(store.StatusFailed)})
		cleanup()
		if serr := d.Sync(context.WithoutCancel(ctx)); serr != nil {
			d.log.Error("route rollback failed", "err", serr)
		}
		return fmt.Errorf("update routes: %w", err)
	}
	logw.Printf("Live at %s", url)

	// 5. Retire what it replaced.
	d.retirePrevious(ctx, p, dep, logw)

	// The source is no longer needed once the image exists.
	_ = os.Remove(d.sourcePath(id))
	return nil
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

func (d *Deployer) sourcePath(id string) string {
	return filepath.Join(d.opts.SourceDir, id+".tar.gz")
}

func (d *Deployer) buildImage(ctx context.Context, p store.Project, dep store.Deployment, logw io.Writer) (image, strategy string, err error) {
	if p.BuildType == store.BuildImage {
		if p.Image == "" {
			return "", "", errors.New("project build type is image but no image is set")
		}
		fmt.Fprintf(logw, "==> Pulling %s\n", p.Image)
		if err := d.rt.PullImage(ctx, p.Image); err != nil {
			return "", "", err
		}
		return p.Image, store.BuildImage, nil
	}
	if p.BuildType == store.BuildStatic {
		return "", "", errors.New("static sites arrive in a later release; use build type auto for now")
	}

	work := filepath.Join(d.opts.BuildDir, dep.ID)
	defer os.RemoveAll(work)
	tag := "parcel/" + p.Name + ":" + ids.Short(dep.ID)
	res, err := d.builder.Build(ctx, builder.Request{
		Source:   d.sourcePath(dep.ID),
		WorkDir:  work,
		RootDir:  p.RootDir,
		Strategy: p.BuildType, // "auto" and "dockerfile" map onto builder strategies
		Tag:      tag,
		Log:      logw,
	})
	if err != nil {
		return "", "", err
	}
	return tag, res.Strategy, nil
}

// containerPort decides which port the app listens on. A Dockerfile that
// EXPOSEs exactly one port wins (e.g. nginx on 80); otherwise the project
// port is used and passed in $PORT, which Railpack-built apps honour.
func (d *Deployer) containerPort(ctx context.Context, p store.Project, image, strategy string, logw io.Writer) (int, error) {
	if strategy == builder.StrategyRailpack {
		return p.Port, nil
	}
	ports, err := d.rt.ImageExposedPorts(ctx, image)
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
		"PARCEL_URL=" + d.URL(d.Host(p.Name)),
	}
	if dep.GitSHA != "" {
		env = append(env, "PARCEL_GIT_SHA="+dep.GitSHA)
	}
	for _, v := range vars { // user values override the defaults above
		env = append(env, v.Key+"="+v.Value)
	}
	return env, nil
}

var healthClient = &http.Client{
	Timeout: 3 * time.Second,
	// A redirect (e.g. to /login) proves the app is up; don't follow it.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// waitHealthy polls until the app returns any non-5xx response, the
// container exits, or the timeout passes.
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

// retirePrevious supersedes the project's other ready deployments in the
// same environment and stops their containers after the drain delay, so
// in-flight requests finish. Images are kept for future rollbacks.
func (d *Deployer) retirePrevious(ctx context.Context, p store.Project, current store.Deployment, logw io.Writer) {
	active, err := d.store.ActiveDeployments(ctx)
	if err != nil {
		d.log.Error("list active deployments", "err", err)
		return
	}
	for _, old := range active {
		if old.ProjectID != p.ID || old.ID == current.ID || old.Environment != current.Environment {
			continue
		}
		if err := d.store.UpdateDeployment(ctx, old.ID, store.DeploymentUpdate{
			Status: store.Ptr(store.StatusSuperseded),
		}); err != nil {
			d.log.Error("supersede deployment", "deployment", old.ID, "err", err)
			continue
		}
		fmt.Fprintf(logw, "==> Retiring previous deployment %s in %s\n", old.ID, d.opts.DrainDelay)
		if old.ContainerID == "" {
			continue
		}
		containerID := old.ContainerID
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			// Drain even if parceld is shutting down; a short wait is fine.
			time.Sleep(d.opts.DrainDelay)
			bg := context.Background()
			if err := d.rt.StopContainer(bg, containerID, 10); err != nil && !errors.Is(err, runtime.ErrNotFound) {
				d.log.Warn("stop old container", "container", containerID, "err", err)
			}
			if err := d.rt.RemoveContainer(bg, containerID); err != nil {
				d.log.Warn("remove old container", "container", containerID, "err", err)
			}
		}()
	}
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
