package monitor

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// HostSample is the machine's cumulative CPU counters and current usage.
type HostSample struct {
	// CPUBusy and CPUTotal are cumulative jiffies from /proc/stat; their
	// deltas give utilisation. Zero when unavailable (non-Linux).
	CPUBusy, CPUTotal uint64
	NCPU              int
	MemUsed, MemTotal uint64 // bytes; zero when unavailable
	DiskUsed          uint64 // bytes, of the filesystem holding the data dir
	DiskTotal         uint64
}

// ReadHost samples the host. procDir is normally "/proc"; dataDir picks
// the filesystem whose usage is reported.
func ReadHost(procDir, dataDir string) HostSample {
	var h HostSample
	h.CPUBusy, h.CPUTotal, h.NCPU = readCPU(procDir + "/stat")
	h.MemUsed, h.MemTotal = readMem(procDir + "/meminfo")
	h.DiskUsed, h.DiskTotal = diskUsage(dataDir)
	return h
}

// readCPU parses the aggregate "cpu" line of /proc/stat.
func readCPU(path string) (busy, total uint64, ncpu int) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 {
			continue
		}
		switch {
		case fields[0] == "cpu":
			// user nice system idle iowait irq softirq steal (guest time
			// is already counted in user/nice).
			for i, v := range fields[1:] {
				if i >= 8 {
					break
				}
				n, _ := strconv.ParseUint(v, 10, 64)
				total += n
				if i != 3 && i != 4 { // idle, iowait
					busy += n
				}
			}
		case strings.HasPrefix(fields[0], "cpu"):
			ncpu++
		}
	}
	return busy, total, ncpu
}

// readMem returns used (total - available) and total RAM.
func readMem(path string) (used, total uint64) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	var avail uint64
	haveAvail := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		n, _ := strconv.ParseUint(fields[1], 10, 64)
		switch fields[0] {
		case "MemTotal:":
			total = n * 1024
		case "MemAvailable:":
			avail, haveAvail = n*1024, true
		}
	}
	if total == 0 || !haveAvail || avail > total {
		return 0, total
	}
	return total - avail, total
}
