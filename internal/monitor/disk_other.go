//go:build !linux && !darwin

package monitor

func diskUsage(string) (used, total uint64) { return 0, 0 }
