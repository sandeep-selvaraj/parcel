// Package builder turns uploaded source into a container image.
//
// It shells out to `docker buildx build`, which gives BuildKit caching and
// works for both strategies: a Dockerfile in the repo, or a Railpack plan
// (zero-config detection for Node, Python, Go, PHP, ...) built through
// Railpack's BuildKit frontend.
package builder

import (
	"context"
	"errors"
	"fmt"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Strategies.
const (
	StrategyAuto       = "auto"
	StrategyDockerfile = "dockerfile"
	StrategyRailpack   = "railpack"
)

// RailpackFrontend is the BuildKit frontend image that builds Railpack plans.
const RailpackFrontend = "ghcr.io/railwayapp/railpack-frontend"

// Request describes one build.
type Request struct {
	// Source is a gzipped tarball of the app's source.
	Source string
	// WorkDir is an empty directory to extract into; the caller removes it.
	WorkDir string
	// RootDir is the app's directory inside the source ("." for the root).
	RootDir string
	// StripComponents drops leading path components when extracting.
	StripComponents int
	// Strategy is StrategyAuto, StrategyDockerfile or StrategyRailpack.
	Strategy string
	// Tag is the image tag to produce.
	Tag string
	// Log receives build output.
	Log io.Writer
}

// Result describes a finished build.
type Result struct {
	Strategy string // the strategy actually used
}

// Builder builds images and static sites.
type Builder interface {
	Build(ctx context.Context, req Request) (Result, error)
	// BuildStatic writes a static site's files to req.OutDir.
	BuildStatic(ctx context.Context, req StaticRequest) (Result, error)
}

// Runner executes a command, streaming its combined output to log.
type Runner func(ctx context.Context, env []string, log io.Writer, name string, args ...string) error

// ExecRunner runs commands with os/exec.
func ExecRunner(ctx context.Context, env []string, log io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.WaitDelay = 10e9 // don't hang on orphaned pipes after cancel
	return cmd.Run()
}

// Docker builds with the docker CLI and buildx.
type Docker struct {
	// DockerHost is passed as DOCKER_HOST when set.
	DockerHost string
	// Run executes commands; defaults to ExecRunner.
	Run Runner
	// LookPath finds executables; defaults to exec.LookPath.
	LookPath func(string) (string, error)
}

var _ Builder = (*Docker)(nil)

// ErrRailpackMissing is returned when a Railpack build is needed but the
// railpack binary isn't installed.
var ErrRailpackMissing = errors.New("no Dockerfile found and railpack is not installed; " +
	"add a Dockerfile or install Railpack (https://railpack.com)")

// Build extracts the source and builds an image tagged req.Tag.
func (d *Docker) Build(ctx context.Context, req Request) (Result, error) {
	run, lookPath := d.Run, d.LookPath
	if run == nil {
		run = ExecRunner
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	logf := func(format string, args ...any) { fmt.Fprintf(req.Log, "==> "+format+"\n", args...) }

	ctxDir, err := extractSource(req.Source, req.WorkDir, req.RootDir, req.StripComponents)
	if err != nil {
		return Result{}, err
	}
	rootDir := req.RootDir
	if rootDir == "" {
		rootDir = "."
	}

	strategy := req.Strategy
	if strategy == "" || strategy == StrategyAuto {
		strategy = DetectStrategy(ctxDir)
	}

	env := d.buildEnv()
	// The label lets upkeep prune Parcel's dangling images without
	// touching anything else on the host.
	args := []string{"buildx", "build", "--load", "--progress=plain", "--tag", req.Tag,
		"--label", runtime.LabelManaged + "=true"}

	switch strategy {
	case StrategyDockerfile:
		df := filepath.Join(ctxDir, "Dockerfile")
		if _, err := os.Stat(df); err != nil {
			return Result{}, fmt.Errorf("build type is dockerfile but %s/Dockerfile does not exist", rootDir)
		}
		logf("Building with Dockerfile")
		args = append(args, "--file", df)
	case StrategyRailpack:
		railpack, err := lookPath("railpack")
		if err != nil {
			return Result{}, ErrRailpackMissing
		}
		logf("No Dockerfile found; detecting framework with Railpack")
		plan := filepath.Join(req.WorkDir, ".parcel-railpack-plan.json")
		info := filepath.Join(req.WorkDir, ".parcel-railpack-info.json")
		if err := run(ctx, nil, req.Log, railpack, "prepare", ctxDir, "--plan-out", plan, "--info-out", info); err != nil {
			return Result{}, fmt.Errorf("railpack prepare: %w", err)
		}
		args = append(args, "--file", plan, "--build-arg", "BUILDKIT_SYNTAX="+RailpackFrontend)
	default:
		return Result{}, fmt.Errorf("unknown build strategy %q", strategy)
	}
	args = append(args, ctxDir)

	logf("docker %s", strings.Join(args, " "))
	if err := run(ctx, env, req.Log, "docker", args...); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("docker build failed: %w", err)
	}
	logf("Built image %s", req.Tag)
	return Result{Strategy: strategy}, nil
}

func (d *Docker) buildEnv() []string {
	env := []string{"BUILDX_NO_DEFAULT_ATTESTATIONS=1"}
	if d.DockerHost != "" {
		env = append(env, "DOCKER_HOST="+d.DockerHost)
	}
	return env
}

// extractSource unpacks the source and returns the app directory in it.
func extractSource(source, workDir, rootDir string, strip int) (string, error) {
	if err := Extract(source, workDir, strip); err != nil {
		return "", err
	}
	if rootDir == "" {
		rootDir = "."
	}
	ctxDir, err := within(workDir, rootDir)
	if err != nil {
		return "", fmt.Errorf("root directory: %w", err)
	}
	if st, err := os.Stat(ctxDir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("root directory %q not found in source", rootDir)
	}
	return ctxDir, nil
}

// DetectStrategy picks Dockerfile when the directory has one, else Railpack.
func DetectStrategy(dir string) string {
	if st, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil && !st.IsDir() {
		return StrategyDockerfile
	}
	return StrategyRailpack
}
