package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Retention outside a service's BackupKeep: failed attempts stay listed
// for diagnosis, and safety copies taken before restores are kept apart so
// a restore never prunes the backup it is restoring.
const (
	failedBackupsKept = 5
	safetyBackupsKept = 2
)

// Backup dumps a service now. It blocks until the backup finishes and
// returns its record (status done or failed).
func (m *Manager) Backup(ctx context.Context, idOrName, trigger string) (store.Backup, error) {
	m.init()
	sv, err := m.Store.GetService(ctx, idOrName)
	if err != nil {
		return store.Backup{}, err
	}
	unlock := m.lock(sv.ID)
	defer unlock()
	return m.backupLocked(ctx, sv.ID, trigger)
}

// StartBackup queues a backup in the background and returns its record
// in the running state.
func (m *Manager) StartBackup(ctx context.Context, idOrName string) (store.Backup, error) {
	m.init()
	sv, err := m.Store.GetService(ctx, idOrName)
	if err != nil {
		return store.Backup{}, err
	}
	if sv.Status != store.ServiceRunning {
		return store.Backup{}, fmt.Errorf("%s is %s, not running", sv.Name, sv.Status)
	}
	b, err := m.Store.CreateBackup(ctx, sv.ID, store.TriggerManual)
	if err != nil {
		return b, err
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		unlock := m.lock(sv.ID)
		defer unlock()
		m.runBackup(context.Background(), b)
	}()
	return b, nil
}

func (m *Manager) backupLocked(ctx context.Context, serviceID, trigger string) (store.Backup, error) {
	b, err := m.Store.CreateBackup(ctx, serviceID, trigger)
	if err != nil {
		return b, err
	}
	return m.runBackup(ctx, b), nil
}

// runBackup performs b, records the outcome and applies retention.
func (m *Manager) runBackup(ctx context.Context, b store.Backup) store.Backup {
	m.backups <- struct{}{}
	defer func() { <-m.backups }()

	err := m.dump(ctx, &b)
	if err != nil {
		b.Status, b.Error = store.BackupFailed, err.Error()
		if b.File != "" {
			_ = os.Remove(b.File)
			b.File = ""
		}
	} else {
		b.Status = store.BackupDone
	}
	if ferr := m.Store.FinishBackup(context.WithoutCancel(ctx), b); ferr != nil {
		m.Log.Error("record backup", "backup", b.ID, "err", ferr)
	}
	if err != nil {
		m.Log.Warn("backup failed", "backup", b.ID, "err", err)
	} else {
		m.Log.Info("backup done", "backup", b.ID, "size", b.SizeBytes, "offsite", b.RemoteKey != "")
	}
	m.prune(context.WithoutCancel(ctx), b.ServiceID)
	m.alertBackup(context.WithoutCancel(ctx), b)
	return b
}

// alertBackup reports scheduled backups that failed, or whose offsite
// copy failed (manual ones report to whoever started them), and their
// recovery.
func (m *Manager) alertBackup(ctx context.Context, b store.Backup) {
	if m.Alerts == nil || b.Trigger != store.TriggerScheduled {
		return
	}
	sv, err := m.Store.GetService(ctx, b.ServiceID)
	if err != nil {
		return
	}
	ev := alerts.Event{
		Event: alerts.EventBackupFailed, Key: "backup:" + sv.ID,
		Link: "/databases/" + sv.Name, Cooldown: time.Minute,
	}
	switch {
	case b.Status == store.BackupFailed:
		ev.Level, ev.Title = store.LevelCritical, "Scheduled backup of "+sv.Name+" failed"
		ev.Body = b.Error
	case b.Error != "": // done locally, offsite copy failed
		ev.Level, ev.Title = store.LevelWarning, "Backup of "+sv.Name+" wasn't copied offsite"
		ev.Body = b.Error + "\nThe local backup is fine; check the S3 settings."
	default:
		ev.Level, ev.Title = store.LevelResolved, "Backups of "+sv.Name+" are working again"
	}
	m.Alerts.Notify(ctx, ev)
}

func (m *Manager) dump(ctx context.Context, b *store.Backup) error {
	sv, err := m.Store.GetServiceSecret(ctx, m.Box, b.ServiceID)
	if err != nil {
		return err
	}
	if sv.Status != store.ServiceRunning {
		return fmt.Errorf("%s is %s, not running", sv.Name, sv.Status)
	}
	e, err := engineFor(sv.Kind)
	if err != nil {
		return err
	}
	dir := m.serviceBackupDir(sv.Name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	name := b.ID + "." + e.backupExt
	b.File = filepath.Join(dir, name)
	argv, env := e.dump(ContainerName(sv.Name), sv.Password, "/backups/"+name)
	if err := m.runTool(ctx, sv, argv, env, []string{dir + ":/backups"}, ""); err != nil {
		return fmt.Errorf("dump: %w", err)
	}

	f, err := os.Open(b.File)
	if err != nil {
		return fmt.Errorf("dump produced no file: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	f.Close()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("dump produced an empty file")
	}
	_ = os.Chmod(b.File, 0o640)
	b.SizeBytes, b.SHA256 = n, hex.EncodeToString(h.Sum(nil))

	if m.Remote != nil {
		key := path.Join(m.RemotePrefix, sv.Name, name)
		if err := m.Remote.Put(ctx, key, b.File); err != nil {
			// The local copy is fine; record why there's no offsite one.
			b.Error = "offsite copy failed: " + err.Error()
			m.Log.Warn("offsite backup upload failed", "backup", b.ID, "err", err)
		} else {
			b.RemoteKey = key
		}
	}
	return nil
}

// runTool runs one of the image's client tools in a throwaway container
// on Parcel's network, as user (default: parceld's uid:gid).
func (m *Manager) runTool(ctx context.Context, sv store.Service, argv, env, volumes []string, user string) error {
	if user == "" {
		user = m.User
	}
	res, err := m.RT.RunOnce(ctx, runtime.ContainerSpec{
		Image: Image(sv), Cmd: argv, Env: env, Network: m.Network, Volumes: volumes, User: user,
		Labels: map[string]string{runtime.LabelService: sv.ID},
	})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("%s exited with %d: %s", argv[0], res.ExitCode, truncate(strings.TrimSpace(res.Output), 500))
	}
	return nil
}

// prune keeps the newest BackupKeep successful backups, plus the newest
// few pre-restore safety copies and failures.
func (m *Manager) prune(ctx context.Context, serviceID string) {
	sv, err := m.Store.GetService(ctx, serviceID)
	if err != nil {
		return
	}
	list, err := m.Store.ListBackups(ctx, serviceID)
	if err != nil {
		return
	}
	done, safety, failed := 0, 0, 0
	for _, b := range list {
		switch {
		case b.Status == store.BackupDone && b.Trigger == store.TriggerPreRestore:
			safety++
			if safety <= safetyBackupsKept {
				continue
			}
		case b.Status == store.BackupDone:
			done++
			if done <= sv.BackupKeep {
				continue
			}
		case b.Status == store.BackupFailed:
			failed++
			if failed <= failedBackupsKept {
				continue
			}
		default:
			continue
		}
		m.removeBackupFiles(ctx, b)
		_ = m.Store.DeleteBackup(ctx, b.ID)
	}
}

func (m *Manager) removeBackupFiles(ctx context.Context, b store.Backup) {
	if b.File != "" && within(m.BackupDir, b.File) {
		_ = os.Remove(b.File)
	}
	if b.RemoteKey != "" && m.Remote != nil {
		if err := m.Remote.Delete(ctx, b.RemoteKey); err != nil {
			m.Log.Warn("delete offsite backup", "key", b.RemoteKey, "err", err)
		}
	}
}

// DeleteBackup removes one backup's files and record.
func (m *Manager) DeleteBackup(ctx context.Context, serviceID, backupID string) error {
	m.init()
	b, err := m.Store.GetBackup(ctx, backupID)
	if err != nil {
		return err
	}
	if b.ServiceID != serviceID {
		return store.ErrNotFound
	}
	if b.Status == store.BackupRunning {
		return errors.New("backup is still running")
	}
	unlock := m.lock(serviceID)
	defer unlock()
	m.removeBackupFiles(ctx, b)
	return m.Store.DeleteBackup(ctx, b.ID)
}

// Restore replaces the service's data with a backup. A safety backup of
// the current data is taken first; it is returned so it can be restored
// if the old data turns out to be needed.
func (m *Manager) Restore(ctx context.Context, serviceID, backupID string) (safety store.Backup, err error) {
	m.init()
	b, err := m.Store.GetBackup(ctx, backupID)
	if err != nil {
		return store.Backup{}, err
	}
	if b.ServiceID != serviceID {
		return store.Backup{}, store.ErrNotFound
	}
	if b.Status != store.BackupDone {
		return store.Backup{}, fmt.Errorf("backup %s is %s; only completed backups can be restored", b.ID, b.Status)
	}
	unlock := m.lock(serviceID)
	defer unlock()

	sv, err := m.Store.GetServiceSecret(ctx, m.Box, serviceID)
	if err != nil {
		return store.Backup{}, err
	}
	e, err := engineFor(sv.Kind)
	if err != nil {
		return store.Backup{}, err
	}

	safety, err = m.backupLocked(ctx, serviceID, store.TriggerPreRestore)
	if err != nil {
		return safety, err
	}
	if safety.Status != store.BackupDone {
		return safety, fmt.Errorf("safety backup of the current data failed, so nothing was changed: %s", safety.Error)
	}

	file, cleanup, err := m.localCopy(ctx, sv, b)
	if err != nil {
		return safety, err
	}
	defer cleanup()
	if err := verifyChecksum(file, b.SHA256); err != nil {
		return safety, err
	}
	dir, name := filepath.Dir(file), filepath.Base(file)

	if e.restore != nil {
		argv, env := e.restore(ContainerName(sv.Name), sv.Password, "/backups/"+name)
		if err := m.runTool(ctx, sv, argv, env, []string{dir + ":/backups:ro"}, ""); err != nil {
			return safety, fmt.Errorf("restore: %w (safety backup %s holds the data from before)", err, safety.ID)
		}
		m.Log.Info("service restored", "service", sv.Name, "backup", b.ID)
		return safety, nil
	}

	// Redis: stop the server (it saves on shutdown), replace dump.rdb in
	// the volume, start it again.
	if err := m.RT.StopContainer(ctx, ContainerName(sv.Name), 30); err != nil && !errors.Is(err, runtime.ErrNotFound) {
		return safety, fmt.Errorf("stop %s: %w", sv.Name, err)
	}
	copyCmd := []string{"sh", "-c", `cp "/backups/$F" /data/dump.rdb && chown redis:redis /data/dump.rdb && chmod 600 /data/dump.rdb`}
	copyErr := m.runTool(ctx, sv, copyCmd, []string{"F=" + name},
		[]string{dir + ":/backups:ro", VolumeName(sv.Name) + ":" + e.dataPath(sv.Version)}, "0:0")
	// Start it again either way; with a failed copy the old data stays.
	m.provision(ctx, sv.ID, false)
	if copyErr != nil {
		return safety, fmt.Errorf("restore: %w", copyErr)
	}
	if cur, _ := m.Store.GetService(ctx, sv.ID); cur.Status != store.ServiceRunning {
		return safety, fmt.Errorf("restore: %s didn't come back up: %s (safety backup %s holds the data from before)",
			sv.Name, cur.Error, safety.ID)
	}
	m.Log.Info("service restored", "service", sv.Name, "backup", b.ID)
	return safety, nil
}

// localCopy returns a local path for the backup, downloading it from the
// remote if the local file is gone.
func (m *Manager) localCopy(ctx context.Context, sv store.Service, b store.Backup) (string, func(), error) {
	if b.File != "" {
		if _, err := os.Stat(b.File); err == nil {
			return b.File, func() {}, nil
		}
	}
	if b.RemoteKey == "" || m.Remote == nil {
		return "", nil, fmt.Errorf("backup %s's file is missing and there is no offsite copy", b.ID)
	}
	dir := m.serviceBackupDir(sv.Name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", nil, err
	}
	dst := filepath.Join(dir, "download-"+path.Base(b.RemoteKey))
	if err := m.Remote.Get(ctx, b.RemoteKey, dst); err != nil {
		return "", nil, fmt.Errorf("download offsite backup: %w", err)
	}
	return dst, func() { os.Remove(dst) }, nil
}

func verifyChecksum(file, want string) error {
	if want == "" {
		return nil
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("backup file is corrupted (sha256 %s, expected %s); not restoring", got[:12], want[:12])
	}
	return nil
}

// BackupFile opens a finished backup for download.
func (m *Manager) BackupFile(ctx context.Context, serviceID, backupID string) (*os.File, store.Backup, func(), error) {
	b, err := m.Store.GetBackup(ctx, backupID)
	if err != nil {
		return nil, b, nil, err
	}
	if b.ServiceID != serviceID || b.Status != store.BackupDone {
		return nil, b, nil, store.ErrNotFound
	}
	sv, err := m.Store.GetService(ctx, serviceID)
	if err != nil {
		return nil, b, nil, err
	}
	file, cleanup, err := m.localCopy(ctx, sv, b)
	if err != nil {
		return nil, b, nil, err
	}
	f, err := os.Open(file)
	if err != nil {
		cleanup()
		return nil, b, nil, err
	}
	return f, b, cleanup, nil
}

// RunScheduler takes scheduled backups until ctx is cancelled, checking
// every interval (default one minute).
func (m *Manager) RunScheduler(ctx context.Context, interval time.Duration) {
	m.init()
	if interval <= 0 {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.RunDueBackups(ctx, time.Now())
	}
}

// RunDueBackups backs up every running service whose last backup
// (attempted or done, excluding pre-restore copies) is older than its
// interval. Services without backups count from their creation.
func (m *Manager) RunDueBackups(ctx context.Context, now time.Time) {
	svs, err := m.Store.ListServices(ctx)
	if err != nil {
		m.Log.Error("list services for backup", "err", err)
		return
	}
	for _, sv := range svs {
		if ctx.Err() != nil {
			return
		}
		if sv.Status != store.ServiceRunning || sv.BackupIntervalHours <= 0 {
			continue
		}
		last := sv.CreatedAt
		list, err := m.Store.ListBackups(ctx, sv.ID)
		if err != nil {
			continue
		}
		for _, b := range list {
			if b.Trigger != store.TriggerPreRestore {
				last = b.CreatedAt
				break
			}
		}
		t, err := time.Parse(time.RFC3339Nano, last)
		if err != nil || now.Sub(t) < time.Duration(sv.BackupIntervalHours)*time.Hour {
			continue
		}
		if _, err := m.Backup(ctx, sv.ID, store.TriggerScheduled); err != nil {
			m.Log.Error("scheduled backup", "service", sv.Name, "err", err)
		}
	}
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}
