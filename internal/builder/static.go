package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Static build strategies.
const (
	StrategyStatic     = "static"      // files served as uploaded
	StrategyStaticNode = "static-node" // built with a package.json script
)

// DefaultNodeImage builds JavaScript static sites.
const DefaultNodeImage = "node:22-alpine"

// StaticRequest describes a static-site build.
type StaticRequest struct {
	Source          string
	WorkDir         string
	RootDir         string
	StripComponents int
	// OutDir receives the site's files; it must not exist yet.
	OutDir string
	// BuildCommand overrides the package.json build script.
	BuildCommand string
	// OutputDir is where the build writes the site, relative to RootDir;
	// empty means detect (dist, build, out, public, _site).
	OutputDir string
	Log       io.Writer
}

// packageManager describes how to install and build a JS project.
type packageManager struct {
	image, install, build string
}

func detectPackageManager(dir string) packageManager {
	has := func(f string) bool {
		_, err := os.Stat(filepath.Join(dir, f))
		return err == nil
	}
	switch {
	case has("bun.lock") || has("bun.lockb"):
		return packageManager{"oven/bun:1-alpine", "bun install --frozen-lockfile", "bun run build"}
	case has("pnpm-lock.yaml"):
		return packageManager{DefaultNodeImage, "corepack enable && pnpm install --frozen-lockfile", "pnpm run build"}
	case has("yarn.lock"):
		return packageManager{DefaultNodeImage, "corepack enable && yarn install", "yarn run build"}
	case has("package-lock.json"):
		return packageManager{DefaultNodeImage, "npm ci", "npm run build"}
	default:
		return packageManager{DefaultNodeImage, "npm install", "npm run build"}
	}
}

// hasBuildScript reports whether package.json defines scripts.build.
func hasBuildScript(dir string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		return false, fmt.Errorf("package.json is not valid JSON: %w", err)
	}
	return pkg.Scripts["build"] != "", nil
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// staticDockerfile builds the site in one stage and leaves only its output
// in the final (scratch) stage, which BuildKit exports to a directory.
func staticDockerfile(pm packageManager, buildCmd, outputDir string) string {
	return fmt.Sprintf(`FROM %s AS build
ENV CI=1 COREPACK_ENABLE_DOWNLOAD_PROMPT=0
WORKDIR /app
COPY . .
RUN %s
RUN %s
RUN set -e; out=%s; \
    if [ -z "$out" ]; then for d in dist build out public _site; do \
      if [ -f "$d/index.html" ]; then out="$d"; break; fi; done; fi; \
    if [ -z "$out" ] || [ ! -d "$out" ]; then \
      echo "Couldn't find the build output (looked for dist, build, out, public and _site with an index.html). Set the project's output_dir." >&2; exit 1; fi; \
    echo "Using build output in $out/"; cp -r "$out" /parcel-out

FROM scratch
COPY --from=build /parcel-out/ /
`, pm.image, pm.install, buildCmd, shellQuote(outputDir))
}

// BuildStatic produces a static site's files in req.OutDir.
func (d *Docker) BuildStatic(ctx context.Context, req StaticRequest) (Result, error) {
	run := d.Run
	if run == nil {
		run = ExecRunner
	}
	logf := func(format string, args ...any) { fmt.Fprintf(req.Log, "==> "+format+"\n", args...) }

	ctxDir, err := extractSource(req.Source, req.WorkDir, req.RootDir, req.StripComponents)
	if err != nil {
		return Result{}, err
	}
	if req.OutputDir != "" {
		if _, err := within(ctxDir, req.OutputDir); err != nil {
			return Result{}, fmt.Errorf("output_dir: %w", err)
		}
	}

	needsBuild, err := hasBuildScript(ctxDir)
	if err != nil {
		return Result{}, err
	}
	if req.BuildCommand != "" {
		needsBuild = true
	}

	if !needsBuild {
		src := ctxDir
		if req.OutputDir != "" {
			src = filepath.Join(ctxDir, req.OutputDir)
		}
		logf("No build script; serving files as uploaded")
		if err := copyTree(src, req.OutDir); err != nil {
			return Result{}, err
		}
		return Result{Strategy: StrategyStatic}, finishStatic(req.OutDir, req.Log)
	}

	pm := detectPackageManager(ctxDir)
	buildCmd := pm.build
	if req.BuildCommand != "" {
		buildCmd = req.BuildCommand
	}
	df := filepath.Join(req.WorkDir, ".parcel-static.Dockerfile")
	if err := os.WriteFile(df, []byte(staticDockerfile(pm, buildCmd, req.OutputDir)), 0o640); err != nil {
		return Result{}, err
	}
	logf("Building static site with %s (%s)", pm.image, buildCmd)
	args := []string{"buildx", "build", "--progress=plain", "--file", df,
		"--output", "type=local,dest=" + req.OutDir, ctxDir}
	if err := run(ctx, d.buildEnv(), req.Log, "docker", args...); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("static build failed: %w", err)
	}
	return Result{Strategy: StrategyStaticNode}, finishStatic(req.OutDir, req.Log)
}

// finishStatic makes the output world-readable (Caddy runs as its own
// user) and checks there is something to serve.
func finishStatic(dir string, log io.Writer) error {
	var files int
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return os.Chmod(p, 0o755)
		}
		files++
		return os.Chmod(p, 0o644)
	})
	if err != nil {
		return err
	}
	if files == 0 {
		return errors.New("the build produced no files")
	}
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		fmt.Fprintln(log, "==> Warning: no index.html at the site root; / will return 404")
	}
	fmt.Fprintf(log, "==> Static site ready (%d files)\n", files)
	return nil
}

// copyTree copies a directory, skipping symlinks that point outside it.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			return nil // extraction already confined links; skip them when serving
		case d.Type().IsRegular():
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
		}
		return nil
	})
}
