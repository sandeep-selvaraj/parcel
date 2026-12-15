// Package version holds build metadata, set at link time via -ldflags.
package version

var (
	Version = "dev"
	Commit  = "none"
)
