//go:build integration

package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestDockerLifecycle runs a real container against the local Docker
// daemon: go test -tags=integration ./internal/runtime
func TestDockerLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	d, err := NewDocker("")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Ping(ctx); err != nil {
		t.Skipf("docker not available: %v", err)
	}

	const image = "nginx:1.27-alpine"
	if err := d.PullImage(ctx, image); err != nil {
		t.Fatal(err)
	}
	const network = "parcel-test"
	if err := d.EnsureNetwork(ctx, network); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureNetwork(ctx, network); err != nil {
		t.Fatalf("EnsureNetwork not idempotent: %v", err)
	}
	// Registered before the container cleanup, so it runs after it.
	t.Cleanup(func() {
		_ = d.doJSON(context.Background(), http.MethodDelete, "/networks/"+network, nil, nil, nil)
	})

	runID := fmt.Sprintf("it-%d", time.Now().UnixNano())
	id, err := d.RunContainer(ctx, ContainerSpec{
		Name:          "parcel-" + runID,
		Image:         image,
		Network:       network,
		ContainerPort: 80,
		Labels:        map[string]string{LabelDeployment: runID},
		MemoryBytes:   64 << 20,
		NanoCPUs:      500_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.RemoveContainer(context.Background(), id) })

	info, err := d.InspectContainer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Running || info.HostPort == 0 {
		t.Fatalf("container not running with a published port: %+v", info)
	}

	// The app must be reachable on loopback via the published port.
	url := fmt.Sprintf("http://127.0.0.1:%d/", info.HostPort)
	var lastErr error
	for i := 0; i < 50; i++ {
		resp, err := http.Get(url)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				lastErr = nil
				break
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		lastErr = err
		time.Sleep(200 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("GET %s: %v", url, lastErr)
	}

	list, err := d.ListContainers(ctx, map[string]string{LabelDeployment: runID})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != id || list[0].HostPort != info.HostPort {
		t.Fatalf("ListContainers = %+v", list)
	}

	if err := d.StopContainer(ctx, id, 5); err != nil {
		t.Fatal(err)
	}
	if info, _ = d.InspectContainer(ctx, id); info.Running {
		t.Fatal("container still running after stop")
	}
	if err := d.RemoveContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.InspectContainer(ctx, id); err == nil {
		t.Fatal("container still exists after remove")
	}
}

// TestRunOnceAndVolumes checks one-shot containers (exit code, output,
// user, volumes) and volume removal.
func TestRunOnceAndVolumes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	d, err := NewDocker("")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Ping(ctx); err != nil {
		t.Skipf("docker not available: %v", err)
	}
	const image = "nginx:1.27-alpine"
	if err := d.PullImage(ctx, image); err != nil {
		t.Fatal(err)
	}
	vol := fmt.Sprintf("parcel-it-%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = d.RemoveVolume(context.Background(), vol) })

	res, err := d.RunOnce(ctx, ContainerSpec{
		Image: image, Volumes: []string{vol + ":/data"},
		Cmd: []string{"sh", "-c", "echo kept > /data/f && id -u && echo to-stderr >&2 && exit 3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || !strings.Contains(res.Output, "to-stderr") || !strings.Contains(res.Output, "0\n") {
		t.Fatalf("res = %+v", res)
	}
	res, err = d.RunOnce(ctx, ContainerSpec{
		Image: image, Volumes: []string{vol + ":/data"}, User: "1234:1234",
		Cmd: []string{"sh", "-c", "cat /data/f && id -u"},
	})
	if err != nil || res.ExitCode != 0 || res.Output != "kept\n1234\n" {
		t.Fatalf("second run: %+v %v", res, err)
	}
	if err := d.RemoveVolume(ctx, vol); err != nil {
		t.Fatal(err)
	}
	if err := d.RemoveVolume(ctx, vol); err != nil {
		t.Fatalf("removing a missing volume: %v", err)
	}
}
