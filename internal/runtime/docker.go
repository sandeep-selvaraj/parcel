package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxAPIVersion is the newest Engine API version this client is written
// against. Older daemons (e.g. Debian's docker.io) are handled by
// negotiating down to whatever the daemon reports.
const maxAPIVersion = "1.47"

// minAPIVersion is the oldest Engine API we support (Docker 20.10).
const minAPIVersion = "1.41"

// Docker talks to the Docker Engine API over HTTP (usually a unix socket).
// It uses only the standard library to keep parceld small.
type Docker struct {
	http    *http.Client
	baseURL string // e.g. "http://docker" for unix sockets

	mu      sync.Mutex
	version string // negotiated API version; empty until first success
}

var _ Runtime = (*Docker)(nil)

// NewDocker returns a client for host, which may be "unix:///path",
// "tcp://host:port", "http://host:port" or empty. Empty falls back to
// $DOCKER_HOST, then /var/run/docker.sock.
func NewDocker(host string) (*Docker, error) {
	if host == "" {
		host = os.Getenv("DOCKER_HOST")
	}
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("parse docker host %q: %w", host, err)
	}
	switch u.Scheme {
	case "unix":
		sock := u.Path
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}
		return newDockerWithClient(&http.Client{Transport: tr}, "http://docker"), nil
	case "tcp", "http":
		return newDockerWithClient(&http.Client{}, "http://"+u.Host), nil
	default:
		return nil, fmt.Errorf("unsupported docker host scheme %q", u.Scheme)
	}
}

func newDockerWithClient(c *http.Client, baseURL string) *Docker {
	return &Docker{http: c, baseURL: strings.TrimSuffix(baseURL, "/")}
}

// apiVersion negotiates with the daemon via /_ping. A successful result is
// cached; failures are not, so parceld recovers if Docker starts later.
func (d *Docker) apiVersion(ctx context.Context) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.version != "" {
		return d.version, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.baseURL+"/_ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("docker unreachable: %w", err)
	}
	resp.Body.Close()
	v, err := negotiate(resp.Header.Get("Api-Version"))
	if err != nil {
		return "", err
	}
	d.version = v
	return v, nil
}

// negotiate picks the API version to use given the daemon's reported one.
func negotiate(server string) (string, error) {
	switch {
	case server == "":
		return minAPIVersion, nil
	case compareVersions(server, minAPIVersion) < 0:
		return "", fmt.Errorf("docker API %s is too old; need >= %s (Docker 20.10+)", server, minAPIVersion)
	case compareVersions(server, maxAPIVersion) < 0:
		return server, nil
	default:
		return maxAPIVersion, nil
	}
}

// compareVersions compares dotted numeric versions like "1.41" and "1.47".
func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// apiError is the Engine API's error body.
type apiError struct {
	Message string `json:"message"`
}

// do sends a versioned request. body is JSON-encoded when non-nil. The
// caller must close the returned response body.
func (d *Docker) do(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
	v, err := d.apiVersion(ctx)
	if err != nil {
		return nil, err
	}
	u := d.baseURL + "/v" + v + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		var e apiError
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(raw, &e) != nil || e.Message == "" {
			e.Message = strings.TrimSpace(string(raw))
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%s %s: %w: %s", method, path, ErrNotFound, e.Message)
		}
		return nil, fmt.Errorf("%s %s: docker returned %d: %s", method, path, resp.StatusCode, e.Message)
	}
	return resp, nil
}

func (d *Docker) doJSON(ctx context.Context, method, path string, query url.Values, body, out any) error {
	resp, err := d.do(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Ping checks the daemon is reachable and new enough.
func (d *Docker) Ping(ctx context.Context) error {
	resp, err := d.do(ctx, http.MethodGet, "/_ping", nil, nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// PullImage pulls ref (e.g. "nginx:1.27-alpine") and waits for completion.
func (d *Docker) PullImage(ctx context.Context, ref string) error {
	name, tag := ref, "latest"
	// Split on the last ":" only if it comes after the last "/" (so
	// "registry:5000/app" keeps its port). Digests ("@sha256:") pass through.
	if !strings.Contains(ref, "@") {
		if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
			name, tag = ref[:i], ref[i+1:]
		}
	}
	q := url.Values{"fromImage": {name}}
	if !strings.Contains(ref, "@") {
		q.Set("tag", tag)
	}
	resp, err := d.do(ctx, http.MethodPost, "/images/create", q, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// The pull streams JSON progress messages; errors arrive in-stream
	// with a 200 status, so we must read to the end and check each one.
	dec := json.NewDecoder(resp.Body)
	for {
		var msg struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&msg); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("pull %s: read progress: %w", ref, err)
		}
		if msg.Error != "" {
			return fmt.Errorf("pull %s: %s", ref, msg.Error)
		}
	}
}

// EnsureNetwork creates a bridge network if it does not exist.
func (d *Docker) EnsureNetwork(ctx context.Context, name string) error {
	resp, err := d.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, nil)
	if err == nil {
		resp.Body.Close()
		return nil
	}
	if !isNotFound(err) {
		return err
	}
	err = d.doJSON(ctx, http.MethodPost, "/networks/create", nil, map[string]any{
		"Name":   name,
		"Driver": "bridge",
		"Labels": map[string]string{LabelManaged: "true"},
	}, nil)
	if err != nil && strings.Contains(err.Error(), "already exists") {
		return nil // lost a race with another creator
	}
	return err
}

// RunContainer creates and starts a container.
func (d *Docker) RunContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	id, err := d.create(ctx, spec, "unless-stopped")
	if err != nil {
		return "", err
	}
	if err := d.doJSON(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		// Don't leave a created-but-dead container behind.
		_ = d.RemoveContainer(context.WithoutCancel(ctx), id)
		return "", fmt.Errorf("start container: %w", err)
	}
	return id, nil
}

func (d *Docker) create(ctx context.Context, spec ContainerSpec, restart string) (string, error) {
	labels := map[string]string{LabelManaged: "true"}
	for k, v := range spec.Labels {
		labels[k] = v
	}

	hostConfig := map[string]any{
		"RestartPolicy": map[string]any{"Name": restart},
		"Memory":        spec.MemoryBytes,
		"NanoCpus":      spec.NanoCPUs,
		"Binds":         spec.Volumes,
		"LogConfig": map[string]any{ // bounded logs so a chatty app can't fill the SD card
			"Type":   "json-file",
			"Config": map[string]string{"max-size": "10m", "max-file": "3"},
		},
	}
	if spec.Network != "" {
		hostConfig["NetworkMode"] = spec.Network
	}
	body := map[string]any{
		"Image":      spec.Image,
		"Env":        spec.Env,
		"Labels":     labels,
		"HostConfig": hostConfig,
	}
	if len(spec.Cmd) > 0 {
		body["Cmd"] = spec.Cmd
	}
	if spec.User != "" {
		body["User"] = spec.User
	}
	if spec.ContainerPort > 0 && restart != "no" {
		port := strconv.Itoa(spec.ContainerPort) + "/tcp"
		body["ExposedPorts"] = map[string]any{port: struct{}{}}
		hostConfig["PortBindings"] = map[string]any{
			port: []map[string]string{{"HostIp": "127.0.0.1", "HostPort": hostPort(spec.HostPort)}},
		}
	}

	q := url.Values{}
	if spec.Name != "" {
		q.Set("name", spec.Name)
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := d.doJSON(ctx, http.MethodPost, "/containers/create", q, body, &created); err != nil {
		return "", fmt.Errorf("create container: %w", err)
	}
	return created.ID, nil
}

// RunOnce runs a container to completion, collects its output and
// removes it.
func (d *Docker) RunOnce(ctx context.Context, spec ContainerSpec) (RunResult, error) {
	id, err := d.create(ctx, spec, "no")
	if err != nil {
		return RunResult{}, err
	}
	defer d.RemoveContainer(context.WithoutCancel(ctx), id)
	if err := d.doJSON(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		return RunResult{}, fmt.Errorf("start container: %w", err)
	}
	var waited struct {
		StatusCode int `json:"StatusCode"`
		Error      *struct {
			Message string `json:"Message"`
		} `json:"Error"`
	}
	if err := d.doJSON(ctx, http.MethodPost, "/containers/"+id+"/wait", nil, nil, &waited); err != nil {
		_ = d.StopContainer(context.WithoutCancel(ctx), id, 1)
		return RunResult{}, fmt.Errorf("wait for container: %w", err)
	}
	if waited.Error != nil && waited.Error.Message != "" {
		return RunResult{}, fmt.Errorf("wait for container: %s", waited.Error.Message)
	}
	res := RunResult{ExitCode: waited.StatusCode}
	if logs, err := d.ContainerLogs(context.WithoutCancel(ctx), id, false, 0); err == nil {
		res.Output = tailString(logs, 64<<10)
		logs.Close()
	}
	return res, nil
}

// tailString reads r and keeps at most the last n bytes.
func tailString(r io.Reader, n int) string {
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 32<<10)
	for {
		k, err := r.Read(chunk)
		buf = append(buf, chunk[:k]...)
		if len(buf) > 2*n {
			buf = append(buf[:0], buf[len(buf)-n:]...)
		}
		if err != nil {
			break
		}
	}
	if len(buf) > n {
		buf = buf[len(buf)-n:]
	}
	return string(buf)
}

// RemoveVolume deletes a named volume.
func (d *Docker) RemoveVolume(ctx context.Context, name string) error {
	err := d.doJSON(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

type inspectResponse struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	RestartCount int    `json:"RestartCount"`
	Config       struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Status    string `json:"Status"`
		Running   bool   `json:"Running"`
		OOMKilled bool   `json:"OOMKilled"`
		ExitCode  int    `json:"ExitCode"`
		StartedAt string `json:"StartedAt"`
	} `json:"State"`
	HostConfig struct {
		Memory int64 `json:"Memory"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
	} `json:"NetworkSettings"`
}

// InspectContainer returns the container's state and published port.
func (d *Docker) InspectContainer(ctx context.Context, id string) (ContainerInfo, error) {
	var r inspectResponse
	if err := d.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &r); err != nil {
		return ContainerInfo{}, err
	}
	info := ContainerInfo{
		ID:           r.ID,
		Name:         strings.TrimPrefix(r.Name, "/"),
		Image:        r.Config.Image,
		State:        r.State.Status,
		Running:      r.State.Running,
		Labels:       r.Config.Labels,
		RestartCount: r.RestartCount,
		OOMKilled:    r.State.OOMKilled,
		ExitCode:     r.State.ExitCode,
		StartedAt:    r.State.StartedAt,
		MemoryLimit:  r.HostConfig.Memory,
	}
	for _, bindings := range r.NetworkSettings.Ports {
		for _, b := range bindings {
			if p, err := strconv.Atoi(b.HostPort); err == nil && p > 0 {
				info.HostPort = p
				break
			}
		}
		if info.HostPort != 0 {
			break
		}
	}
	return info, nil
}

// StopContainer stops a container, killing it after timeoutSec. Stopping
// an already-stopped container is not an error.
func (d *Docker) StopContainer(ctx context.Context, id string, timeoutSec int) error {
	q := url.Values{"t": {strconv.Itoa(timeoutSec)}}
	// The daemon blocks for up to timeoutSec, so give the request headroom.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec+30)*time.Second)
	defer cancel()
	return d.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop", q, nil, nil)
}

// RemoveContainer force-removes a container and its anonymous volumes.
// Removing a missing container is not an error.
func (d *Docker) RemoveContainer(ctx context.Context, id string) error {
	q := url.Values{"force": {"true"}, "v": {"true"}}
	err := d.doJSON(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), q, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// ListContainers returns containers carrying all of the given labels.
func (d *Docker) ListContainers(ctx context.Context, labels map[string]string) ([]ContainerInfo, error) {
	var filters []string
	for k, v := range labels {
		filters = append(filters, k+"="+v)
	}
	f, _ := json.Marshal(map[string][]string{"label": filters})
	q := url.Values{"all": {"true"}, "filters": {string(f)}}

	var list []struct {
		ID     string            `json:"Id"`
		Names  []string          `json:"Names"`
		Image  string            `json:"Image"`
		State  string            `json:"State"`
		Labels map[string]string `json:"Labels"`
		Ports  []struct {
			IP         string `json:"IP"`
			PublicPort int    `json:"PublicPort"`
		} `json:"Ports"`
	}
	if err := d.doJSON(ctx, http.MethodGet, "/containers/json", q, nil, &list); err != nil {
		return nil, err
	}
	out := make([]ContainerInfo, 0, len(list))
	for _, c := range list {
		info := ContainerInfo{
			ID:      c.ID,
			Image:   c.Image,
			State:   c.State,
			Running: c.State == "running",
			Labels:  c.Labels,
		}
		if len(c.Names) > 0 {
			info.Name = strings.TrimPrefix(c.Names[0], "/")
		}
		for _, p := range c.Ports {
			if p.PublicPort > 0 {
				info.HostPort = p.PublicPort
				break
			}
		}
		out = append(out, info)
	}
	return out, nil
}

func hostPort(p int) string {
	if p <= 0 {
		return ""
	}
	return strconv.Itoa(p)
}

// RemoveImage untags (and, if unused, deletes) an image. It fails if a
// container still uses it.
func (d *Docker) RemoveImage(ctx context.Context, ref string) error {
	err := d.doJSON(ctx, http.MethodDelete, "/images/"+ref, nil, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// ImageExposedPorts returns the TCP ports declared with EXPOSE, sorted.
func (d *Docker) ImageExposedPorts(ctx context.Context, ref string) ([]int, error) {
	var r struct {
		Config struct {
			ExposedPorts map[string]struct{} `json:"ExposedPorts"`
		} `json:"Config"`
	}
	if err := d.doJSON(ctx, http.MethodGet, "/images/"+ref+"/json", nil, nil, &r); err != nil {
		return nil, err
	}
	var ports []int
	for k := range r.Config.ExposedPorts {
		num, proto, _ := strings.Cut(k, "/")
		if proto != "" && proto != "tcp" {
			continue
		}
		if p, err := strconv.Atoi(num); err == nil {
			ports = append(ports, p)
		}
	}
	sort.Ints(ports)
	return ports, nil
}

// ContainerLogs streams logs, demultiplexing Docker's stdout/stderr framing.
func (d *Docker) ContainerLogs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error) {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "follow": {strconv.FormatBool(follow)}}
	if tail > 0 {
		q.Set("tail", strconv.Itoa(tail))
	}
	resp, err := d.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", q, nil)
	if err != nil {
		return nil, err
	}
	// Containers created without a TTY (all of ours) use the multiplexed
	// format; a TTY container sends raw text.
	if resp.Header.Get("Content-Type") == "application/vnd.docker.raw-stream" {
		return resp.Body, nil
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(demux(pw, resp.Body))
		resp.Body.Close()
	}()
	return pr, nil
}

// demux copies Docker's multiplexed log stream (8-byte header: stream
// type, 3 zero bytes, big-endian payload length) to w as plain text.
func demux(w io.Writer, r io.Reader) error {
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		n := int64(hdr[4])<<24 | int64(hdr[5])<<16 | int64(hdr[6])<<8 | int64(hdr[7])
		if _, err := io.CopyN(w, r, n); err != nil {
			return err
		}
	}
}

func isNotFound(err error) bool {
	return errors.Is(err, ErrNotFound)
}
