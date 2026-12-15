package services

import (
	"context"
	"errors"
	"fmt"
	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/ids"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Remote is offsite backup storage (implemented by s3.Client).
type Remote interface {
	Put(ctx context.Context, key, file string) error
	Get(ctx context.Context, key, dst string) error
	Delete(ctx context.Context, key string) error
}

// Manager creates, links, backs up and restores services.
// Alerter raises alerts (implemented by alerts.Notifier).
type Alerter interface {
	Notify(ctx context.Context, ev alerts.Event) bool
}

type Manager struct {
	Store   *store.Store
	Box     store.Sealer
	RT      runtime.Runtime
	Network string
	// BackupDir holds one directory of backup files per service.
	BackupDir string
	// Remote, if set, receives a copy of every backup.
	Remote       Remote
	RemotePrefix string
	Log          *slog.Logger
	// Alerts, if set, hears about failed scheduled backups.
	Alerts Alerter

	// ReadyTimeout bounds how long a new service may take to accept
	// connections (MySQL's first start is slow on a Pi). Default 5m.
	ReadyTimeout time.Duration
	// ProbeInterval is the pause between readiness probes. Default 2s.
	ProbeInterval time.Duration
	// User runs backup containers as this "uid:gid" so the files they
	// write belong to parceld. Default: parceld's own uid:gid.
	User string

	wg      sync.WaitGroup
	mu      sync.Mutex
	locks   map[string]*sync.Mutex // per service: one backup/restore/delete at a time
	backups chan struct{}          // limits concurrent backups host-wide
}

func (m *Manager) init() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locks == nil {
		m.locks = map[string]*sync.Mutex{}
		m.backups = make(chan struct{}, 1)
	}
	if m.ReadyTimeout == 0 {
		m.ReadyTimeout = 5 * time.Minute
	}
	if m.ProbeInterval == 0 {
		m.ProbeInterval = 2 * time.Second
	}
	if m.User == "" {
		m.User = strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	}
	if m.Log == nil {
		m.Log = slog.Default()
	}
}

func (m *Manager) lock(serviceID string) func() {
	m.init()
	m.mu.Lock()
	l, ok := m.locks[serviceID]
	if !ok {
		l = &sync.Mutex{}
		m.locks[serviceID] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// Wait blocks until background provisioning and backups finish.
func (m *Manager) Wait() { m.wg.Wait() }

// CreateRequest describes a new service.
type CreateRequest struct {
	Name                string
	Kind                string
	Version             string // default: the kind's DefaultVersion
	MemoryLimitMB       *int
	BackupIntervalHours *int // default 24; 0 disables scheduled backups
	BackupKeep          int  // default 7
}

// Create records a service and starts provisioning it in the background:
// pulling the image can take minutes on a Pi. Poll the service's status.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (store.Service, error) {
	m.init()
	e, err := engineFor(req.Kind)
	if err != nil {
		return store.Service{}, err
	}
	if req.Version == "" {
		req.Version = e.defaultVersion
	}
	if req.MemoryLimitMB != nil && *req.MemoryLimitMB < 32 {
		return store.Service{}, errors.New("memory_limit_mb must be at least 32")
	}
	interval := 24
	if req.BackupIntervalHours != nil {
		interval = *req.BackupIntervalHours
	}
	if interval < 0 || req.BackupKeep < 0 {
		return store.Service{}, errors.New("backup settings must not be negative")
	}
	sv, err := m.Store.CreateService(ctx, m.Box, store.Service{
		Name: req.Name, Kind: req.Kind, Version: req.Version, MemoryLimitMB: req.MemoryLimitMB,
		BackupIntervalHours: interval, BackupKeep: req.BackupKeep,
	}, ids.Random(24))
	if err != nil {
		return store.Service{}, err
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.provision(context.Background(), sv.ID, true)
	}()
	return sv, nil
}

// provision (re)creates the service's container on its volume and waits
// until it accepts connections. pull fetches the image first.
func (m *Manager) provision(ctx context.Context, id string, pull bool) {
	sv, err := m.Store.GetServiceSecret(ctx, m.Box, id)
	if err != nil {
		m.Log.Error("provision service", "service", id, "err", err)
		return
	}
	fail := func(err error) {
		m.Log.Error("service failed to start", "service", sv.Name, "err", err)
		_ = m.Store.SetServiceState(ctx, sv.ID, store.ServiceFailed, "", err.Error())
	}
	e, err := engineFor(sv.Kind)
	if err != nil {
		fail(err)
		return
	}
	_ = m.Store.SetServiceState(ctx, sv.ID, store.ServiceCreating, "", "")
	if pull {
		m.Log.Info("pulling service image", "service", sv.Name, "image", Image(sv))
		if err := m.RT.PullImage(ctx, Image(sv)); err != nil {
			fail(fmt.Errorf("pull %s: %w", Image(sv), err))
			return
		}
	}
	if err := m.RT.EnsureNetwork(ctx, m.Network); err != nil {
		fail(err)
		return
	}
	// A leftover container with this name (e.g. from a crash) would block
	// the new one; the data lives in the volume, not the container.
	_ = m.RT.RemoveContainer(ctx, ContainerName(sv.Name))

	spec := runtime.ContainerSpec{
		Name:    ContainerName(sv.Name),
		Image:   Image(sv),
		Env:     e.env(sv.Password),
		Network: m.Network,
		Labels:  map[string]string{runtime.LabelService: sv.ID},
		Volumes: []string{VolumeName(sv.Name) + ":" + e.dataPath(sv.Version)},
	}
	if e.cmd != nil {
		spec.Cmd = e.cmd(sv.Password)
	}
	if sv.MemoryLimitMB != nil {
		spec.MemoryBytes = int64(*sv.MemoryLimitMB) << 20
	}
	cid, err := m.RT.RunContainer(ctx, spec)
	if err != nil {
		fail(err)
		return
	}
	if err := m.waitReady(ctx, sv, e, cid); err != nil {
		fail(err)
		return
	}
	m.Log.Info("service ready", "service", sv.Name, "kind", sv.Kind, "version", sv.Version)
	_ = m.Store.SetServiceState(ctx, sv.ID, store.ServiceRunning, cid, "")
}

func (m *Manager) waitReady(ctx context.Context, sv store.Service, e engine, cid string) error {
	deadline := time.Now().Add(m.ReadyTimeout)
	var last string
	for {
		info, err := m.RT.InspectContainer(ctx, cid)
		if err == nil && !info.Running && info.State != "created" && info.State != "restarting" {
			return fmt.Errorf("container %s exited during startup; see `docker logs %s`", info.State, ContainerName(sv.Name))
		}
		argv, env := e.probe.cmd(ContainerName(sv.Name), sv.Password)
		res, err := m.RT.RunOnce(ctx, runtime.ContainerSpec{Image: Image(sv), Cmd: argv, Env: env, Network: m.Network})
		if err == nil && res.ExitCode == 0 && strings.Contains(res.Output, e.probe.expected) {
			return nil
		}
		if err != nil {
			last = err.Error()
		} else {
			last = strings.TrimSpace(res.Output)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not ready after %s: %s", m.ReadyTimeout, truncate(last, 300))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.ProbeInterval):
		}
	}
}

// Reconcile runs at startup: services whose container is missing are
// recreated on their existing volume, and ones interrupted while being
// created are retried.
func (m *Manager) Reconcile(ctx context.Context) error {
	m.init()
	if err := m.Store.FailRunningBackups(ctx); err != nil {
		return err
	}
	svs, err := m.Store.ListServices(ctx)
	if err != nil {
		return err
	}
	for _, sv := range svs {
		missing := sv.ContainerID == ""
		if !missing {
			if _, err := m.RT.InspectContainer(ctx, sv.ContainerID); errors.Is(err, runtime.ErrNotFound) {
				missing = true
			}
		}
		if sv.Status == store.ServiceCreating || (sv.Status == store.ServiceRunning && missing) {
			m.Log.Info("recreating service container", "service", sv.Name)
			id := sv.ID
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				m.provision(context.Background(), id, true)
			}()
		}
	}
	return nil
}

// Retry re-provisions a failed service (e.g. after fixing its version).
func (m *Manager) Retry(ctx context.Context, idOrName string) (store.Service, error) {
	m.init()
	sv, err := m.Store.GetService(ctx, idOrName)
	if err != nil {
		return sv, err
	}
	if sv.Status == store.ServiceCreating {
		return sv, errors.New("service is already starting")
	}
	unlock := m.lock(sv.ID)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer unlock()
		m.provision(context.Background(), sv.ID, true)
	}()
	sv.Status = store.ServiceCreating
	return sv, nil
}

// Delete removes a service's container, data volume and backups. It
// refuses while projects are linked unless force is set.
func (m *Manager) Delete(ctx context.Context, idOrName string, force bool) error {
	m.init()
	sv, err := m.Store.GetService(ctx, idOrName)
	if err != nil {
		return err
	}
	links, err := m.Store.ListLinks(ctx, sv.ID, "")
	if err != nil {
		return err
	}
	if len(links) > 0 && !force {
		names := make([]string, len(links))
		for i, l := range links {
			names[i] = l.ProjectName
		}
		return fmt.Errorf("%w: %s is linked to %s; unlink first or force", store.ErrConflict, sv.Name, strings.Join(names, ", "))
	}
	unlock := m.lock(sv.ID)
	defer unlock()

	if err := m.RT.RemoveContainer(ctx, ContainerName(sv.Name)); err != nil {
		return fmt.Errorf("remove container: %w", err)
	}
	if err := m.RT.RemoveVolume(ctx, VolumeName(sv.Name)); err != nil {
		return fmt.Errorf("remove volume: %w", err)
	}
	backups, err := m.Store.ListBackups(ctx, sv.ID)
	if err != nil {
		return err
	}
	for _, b := range backups {
		m.removeBackupFiles(ctx, b)
	}
	_ = os.RemoveAll(m.serviceBackupDir(sv.Name))
	return m.Store.DeleteService(ctx, sv.ID)
}

// LinkedEnv returns KEY=value pairs for the services linked to a project,
// for the given environment (production or preview).
func (m *Manager) LinkedEnv(ctx context.Context, projectID, environment string) ([]string, error) {
	links, err := m.Store.ListLinks(ctx, "", projectID)
	if err != nil {
		return nil, err
	}
	var env []string
	for _, l := range links {
		if l.Scope != store.LinkAll && l.Scope != environment {
			continue
		}
		sv, err := m.Store.GetServiceSecret(ctx, m.Box, l.ServiceID)
		if err != nil {
			return nil, err
		}
		env = append(env, l.EnvPrefix+EnvVar(sv.Kind)+"="+URL(sv))
	}
	return env, nil
}

func (m *Manager) serviceBackupDir(name string) string { return filepath.Join(m.BackupDir, name) }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
