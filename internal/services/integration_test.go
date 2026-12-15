//go:build integration

package services

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/ids"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// TestRealEngines runs each database for real and checks backup and
// restore round-trip data: go test -tags=integration ./internal/services
// Set PARCEL_IT_KINDS=postgres,redis to run a subset.
func TestRealEngines(t *testing.T) {
	kinds := []string{store.KindPostgres, store.KindMySQL, store.KindRedis}
	if v := os.Getenv("PARCEL_IT_KINDS"); v != "" {
		kinds = strings.Split(v, ",")
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) { testEngine(t, kind) })
	}
}

// sql runs a statement through the engine's own client.
func sqlCmd(kind, host, pw, stmt string) ([]string, []string) {
	switch kind {
	case store.KindPostgres:
		return []string{"psql", "-h", host, "-U", dbUser, "-d", dbName, "-tAc", stmt}, []string{"PGPASSWORD=" + pw}
	case store.KindMySQL:
		return []string{"mysql", "-h", host, "-u", dbUser, "-N", "-e", stmt, dbName}, []string{"MYSQL_PWD=" + pw}
	default: // redis: stmt is a space-separated command
		return append([]string{"redis-cli", "-h", host, "--no-auth-warning"}, strings.Fields(stmt)...),
			[]string{"REDISCLI_AUTH=" + pw}
	}
}

func testEngine(t *testing.T, kind string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	d, err := runtime.NewDocker("")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Ping(ctx); err != nil {
		t.Skipf("docker not available: %v", err)
	}
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() }) // registered first, so it runs after Delete
	box, _ := secrets.New(make([]byte, secrets.KeySize))
	// macOS temp dirs may not be shared with the Docker VM; $HOME is.
	backupDir := filepath.Join(dir, "backups")
	if home, err := os.UserHomeDir(); err == nil {
		backupDir, _ = os.MkdirTemp(filepath.Join(home, ".cache"), "parcel-it-")
		defer os.RemoveAll(backupDir)
	}
	const network = "parcel-it"
	m := &Manager{Store: st, Box: box, RT: d, Network: network, BackupDir: backupDir,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	name := "it-" + kind + "-" + ids.Random(4)
	t.Cleanup(func() {
		if err := m.Delete(context.Background(), name, true); err != nil {
			t.Errorf("delete: %v", err)
		}
		if out, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "name="+VolumeName(name)).Output(); len(out) > 0 {
			t.Errorf("volume %s left behind", VolumeName(name))
		}
		_ = exec.Command("docker", "network", "rm", network).Run()
	})

	sv, err := m.Create(ctx, CreateRequest{Name: name, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	m.Wait()
	sv, _ = st.GetServiceSecret(ctx, box, sv.ID)
	if sv.Status != store.ServiceRunning {
		t.Fatalf("not running: %s", sv.Error)
	}
	t.Logf("%s ready in %s", kind, time.Since(start).Round(time.Second))

	run := func(stmt string) string {
		t.Helper()
		argv, env := sqlCmd(kind, ContainerName(name), sv.Password, stmt)
		res, err := d.RunOnce(ctx, runtime.ContainerSpec{Image: Image(sv), Cmd: argv, Env: env, Network: network})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%q: %v %+v", stmt, err, res)
		}
		return strings.TrimSpace(res.Output)
	}
	q := map[string][3]string{
		store.KindPostgres: {"CREATE TABLE t (v text); INSERT INTO t VALUES ('before')", "SELECT v FROM t", "UPDATE t SET v = 'after'"},
		store.KindMySQL:    {"CREATE TABLE t (v text); INSERT INTO t VALUES ('before')", "SELECT v FROM t", "UPDATE t SET v = 'after'"},
		store.KindRedis:    {"SET k before", "GET k", "SET k after"},
	}[kind]
	write, read, change := q[0], q[1], q[2]

	run(write)
	b, err := m.Backup(ctx, name, store.TriggerManual)
	if err != nil || b.Status != store.BackupDone {
		t.Fatalf("backup: %+v %v", b, err)
	}
	t.Logf("backup %s: %d bytes", filepath.Base(b.File), b.SizeBytes)
	run(change)
	if got := run(read); got != "after" {
		t.Fatalf("after change: %q", got)
	}

	safety, err := m.Restore(ctx, sv.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := run(read); got != "before" {
		t.Fatalf("after restore: %q", got)
	}
	// And back again, from the safety copy.
	if _, err := m.Restore(ctx, sv.ID, safety.ID); err != nil {
		t.Fatal(err)
	}
	if got := run(read); got != "after" {
		t.Fatalf("after restoring the safety copy: %q", got)
	}
	_ = d.RemoveContainer(ctx, ContainerName(name))
}
