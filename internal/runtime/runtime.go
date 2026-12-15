// Package runtime manages app and service containers.
//
// The Runtime interface is what the deployer and services packages depend
// on; Docker is the production implementation and tests use fakes.
package runtime

import (
	"context"
	"errors"
)

// Labels parceld puts on every container it creates, so it can find and
// garbage-collect them without touching anything else on the host.
const (
	LabelManaged    = "dev.parcel.managed"
	LabelProject    = "dev.parcel.project"
	LabelDeployment = "dev.parcel.deployment"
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
	// When set, it is published on 127.0.0.1 with a random host port so the
	// host's Caddy can reach it without exposing it publicly.
	ContainerPort int

	MemoryBytes int64    // 0 = unlimited
	NanoCPUs    int64    // 1e9 = one CPU; 0 = unlimited
	Volumes     []string // "name:/path" or "/host:/path" binds
}

// ContainerInfo is the subset of container state parceld cares about.
type ContainerInfo struct {
	ID      string
	Name    string
	Image   string
	State   string // created, running, exited, ...
	Running bool
	Labels  map[string]string
	// HostPort is the 127.0.0.1 port mapped to ContainerSpec.ContainerPort,
	// or 0 if nothing is published.
	HostPort int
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
}
