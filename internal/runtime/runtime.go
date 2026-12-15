// Package runtime manages app and service containers.
//
// The Runtime interface is what the deployer and services packages depend
// on; Docker is the production implementation and tests use fakes.
package runtime

import (
	"context"
	"errors"
	"io"
)

// Labels parceld puts on every container it creates, so it can find and
// garbage-collect them without touching anything else on the host.
const (
	LabelManaged    = "dev.parcel.managed"
	LabelProject    = "dev.parcel.project"
	LabelDeployment = "dev.parcel.deployment"
	LabelService    = "dev.parcel.service"
)

// ErrNotFound is returned when a container or image does not exist.
var ErrNotFound = errors.New("not found")

// ContainerSpec describes a container to run.
type ContainerSpec struct {
	Name    string
	Image   string
	Env     []string // KEY=value
	Labels  map[string]string
	Network string // user-defined bridge network to attach to

	// ContainerPort is the port the app listens on inside the container.
	// When set, it is published on 127.0.0.1 so the host's Caddy can reach
	// it without exposing it publicly.
	ContainerPort int
	// HostPort pins the 127.0.0.1 port ContainerPort is published on.
	// 0 picks a random port, but Docker may change it when the container
	// restarts, so deployments always pin one.
	HostPort int

	MemoryBytes int64    // 0 = unlimited
	NanoCPUs    int64    // 1e9 = one CPU; 0 = unlimited
	Volumes     []string // "name:/path" or "/host:/path" binds

	Cmd  []string // overrides the image's CMD when set
	User string   // "uid:gid" to run as; empty uses the image default
}

// RunResult is the outcome of a one-shot container.
type RunResult struct {
	ExitCode int
	// Output is the container's combined stdout/stderr, truncated to the
	// last 64 KiB.
	Output string
}

// ContainerInfo is the subset of container state parceld cares about.
type ContainerInfo struct {
	ID      string
	Name    string
	Image   string
	State   string // created, running, restarting, exited, ...
	Running bool
	// RestartCount is how many times Docker has restarted the container
	// (non-zero during startup means it is crash-looping).
	RestartCount int
	Labels       map[string]string
	// HostPort is the 127.0.0.1 port mapped to ContainerSpec.ContainerPort,
	// or 0 if nothing is published.
	HostPort int

	// Set by InspectContainer only.
	OOMKilled   bool   // the last exit was the kernel's OOM killer
	ExitCode    int    // of the last exit
	StartedAt   string // RFC 3339, of the current (or last) run
	MemoryLimit int64  // bytes; 0 = unlimited
}

// Runtime is the container engine parceld drives.
type Runtime interface {
	Ping(ctx context.Context) error
	PullImage(ctx context.Context, ref string) error
	EnsureNetwork(ctx context.Context, name string) error
	// RunContainer creates and starts a container, returning its ID.
	RunContainer(ctx context.Context, spec ContainerSpec) (string, error)
	InspectContainer(ctx context.Context, id string) (ContainerInfo, error)
	StopContainer(ctx context.Context, id string, timeoutSec int) error
	RemoveContainer(ctx context.Context, id string) error
	// ListContainers returns all containers (running or not) carrying every given label.
	ListContainers(ctx context.Context, labels map[string]string) ([]ContainerInfo, error)
	// RemoveImage deletes an image tag. Removing a missing image is not an error.
	RemoveImage(ctx context.Context, ref string) error
	// ImageExposedPorts returns the TCP ports an image declares with EXPOSE.
	ImageExposedPorts(ctx context.Context, ref string) ([]int, error)
	// RunOnce runs a container to completion and removes it. Spec ports
	// are ignored; the container is never restarted.
	RunOnce(ctx context.Context, spec ContainerSpec) (RunResult, error)
	// RemoveVolume deletes a named volume. Removing a missing volume is
	// not an error.
	RemoveVolume(ctx context.Context, name string) error
	// ContainerLogs streams a container's combined stdout/stderr as text.
	// tail <= 0 returns all lines.
	ContainerLogs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error)
}
