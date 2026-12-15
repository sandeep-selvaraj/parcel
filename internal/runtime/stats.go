package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Stats are a container's cumulative resource counters at one moment.
// Rates come from the difference between two samples.
type Stats struct {
	Read     time.Time
	CPUNanos uint64 // total CPU time used since the container started
	MemBytes uint64 // in use, excluding reclaimable page cache
	MemLimit uint64 // as Docker reports it (host RAM when unlimited)
	NetRx    uint64 // bytes received, all interfaces
	NetTx    uint64
}

type statsResponse struct {
	Read     time.Time `json:"read"`
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
}

// ContainerStats reads a container's counters once (without Docker's
// one-second sampling wait).
func (d *Docker) ContainerStats(ctx context.Context, id string) (Stats, error) {
	q := url.Values{"stream": {"false"}, "one-shot": {"true"}}
	var r statsResponse
	if err := d.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/stats", q, nil, &r); err != nil {
		return Stats{}, err
	}
	return r.stats(), nil
}

func (r statsResponse) stats() Stats {
	s := Stats{
		Read:     r.Read,
		CPUNanos: r.CPUStats.CPUUsage.TotalUsage,
		MemBytes: r.MemoryStats.Usage,
		MemLimit: r.MemoryStats.Limit,
	}
	// Match `docker stats`: page cache the kernel can reclaim isn't "used".
	// cgroup v2 reports inactive_file, v1 total_inactive_file.
	cache, ok := r.MemoryStats.Stats["inactive_file"]
	if !ok {
		cache = r.MemoryStats.Stats["total_inactive_file"]
	}
	if cache < s.MemBytes {
		s.MemBytes -= cache
	}
	for _, n := range r.Networks {
		s.NetRx += n.RxBytes
		s.NetTx += n.TxBytes
	}
	return s
}

// HostInfo is what the Docker daemon knows about its machine.
type HostInfo struct {
	NCPU          int
	MemTotal      uint64
	ServerVersion string
	DockerRootDir string
}

// Info returns the daemon's host information.
func (d *Docker) Info(ctx context.Context) (HostInfo, error) {
	var r struct {
		NCPU          int    `json:"NCPU"`
		MemTotal      uint64 `json:"MemTotal"`
		ServerVersion string `json:"ServerVersion"`
		DockerRootDir string `json:"DockerRootDir"`
	}
	if err := d.doJSON(ctx, http.MethodGet, "/info", nil, nil, &r); err != nil {
		return HostInfo{}, err
	}
	return HostInfo{NCPU: r.NCPU, MemTotal: r.MemTotal, ServerVersion: r.ServerVersion, DockerRootDir: r.DockerRootDir}, nil
}

// Image is a local image.
type Image struct {
	ID      string
	Tags    []string // repo:tag references
	Size    int64
	Created time.Time
}

// ListImages returns images whose reference matches pattern (e.g.
// "parcel/*"), or all images if pattern is empty.
func (d *Docker) ListImages(ctx context.Context, pattern string) ([]Image, error) {
	q := url.Values{}
	if pattern != "" {
		f, _ := json.Marshal(map[string][]string{"reference": {pattern}})
		q.Set("filters", string(f))
	}
	var list []struct {
		ID       string   `json:"Id"`
		RepoTags []string `json:"RepoTags"`
		Size     int64    `json:"Size"`
		Created  int64    `json:"Created"`
	}
	if err := d.doJSON(ctx, http.MethodGet, "/images/json", q, nil, &list); err != nil {
		return nil, err
	}
	out := make([]Image, 0, len(list))
	for _, im := range list {
		var tags []string
		for _, t := range im.RepoTags {
			if t != "<none>:<none>" {
				tags = append(tags, t)
			}
		}
		out = append(out, Image{ID: im.ID, Tags: tags, Size: im.Size, Created: time.Unix(im.Created, 0)})
	}
	return out, nil
}

// PruneImages removes dangling (untagged) images carrying label (e.g.
// "dev.parcel.managed"), returning the bytes reclaimed.
func (d *Docker) PruneImages(ctx context.Context, label string) (uint64, error) {
	filters := map[string][]string{"dangling": {"true"}}
	if label != "" {
		filters["label"] = []string{label}
	}
	f, _ := json.Marshal(filters)
	var r struct {
		SpaceReclaimed uint64 `json:"SpaceReclaimed"`
	}
	err := d.doJSON(ctx, http.MethodPost, "/images/prune", url.Values{"filters": {string(f)}}, nil, &r)
	return r.SpaceReclaimed, err
}

// PruneBuildCache removes BuildKit cache entries unused for longer than
// olderThan, returning the bytes reclaimed.
func (d *Docker) PruneBuildCache(ctx context.Context, olderThan time.Duration) (uint64, error) {
	f, _ := json.Marshal(map[string][]string{"until": {olderThan.String()}})
	var r struct {
		SpaceReclaimed uint64 `json:"SpaceReclaimed"`
	}
	// Pruning a large cache can take a while.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	err := d.doJSON(ctx, http.MethodPost, "/build/prune", url.Values{"filters": {string(f)}}, nil, &r)
	if err != nil && strings.Contains(err.Error(), "404") {
		return 0, nil // daemon without BuildKit
	}
	if err != nil {
		return 0, fmt.Errorf("prune build cache: %w", err)
	}
	return r.SpaceReclaimed, nil
}

// ListVolumes returns the names of volumes whose name starts with prefix.
func (d *Docker) ListVolumes(ctx context.Context, prefix string) ([]string, error) {
	f, _ := json.Marshal(map[string][]string{"name": {prefix}})
	var r struct {
		Volumes []struct {
			Name string `json:"Name"`
		} `json:"Volumes"`
	}
	if err := d.doJSON(ctx, http.MethodGet, "/volumes", url.Values{"filters": {string(f)}}, nil, &r); err != nil {
		return nil, err
	}
	var out []string
	for _, v := range r.Volumes {
		if strings.HasPrefix(v.Name, prefix) { // the filter matches substrings
			out = append(out, v.Name)
		}
	}
	return out, nil
}
