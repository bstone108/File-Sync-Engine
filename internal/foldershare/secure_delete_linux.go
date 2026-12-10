//go:build linux

package foldershare

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func classifyPathOS(path string) string {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err == nil {
		switch uint32(stat.Type) {
		case 0x9123683E, 0x2fc12fc1, 0x42535041:
			return "cow"
		}
	}
	device := mountDevice(path)
	if device == "" {
		return "unknown"
	}
	base := strings.TrimRight(filepath.Base(device), "0123456789")
	data, err := os.ReadFile("/sys/block/" + base + "/queue/rotational")
	if err != nil {
		return "unknown"
	}
	switch strings.TrimSpace(string(data)) {
	case "0":
		return "ssd"
	case "1":
		return "rotational"
	default:
		return "unknown"
	}
}

func mountDevice(path string) string {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	best := ""
	bestLen := -1
	clean := filepath.Clean(path)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		point := fields[4]
		if clean != point && !strings.HasPrefix(clean, point+"/") {
			continue
		}
		if len(point) < bestLen {
			continue
		}
		sep := -1
		for i, field := range fields {
			if field == "-" && i+2 < len(fields) {
				sep = i
				break
			}
		}
		if sep < 0 {
			continue
		}
		best = fields[sep+2]
		bestLen = len(point)
	}
	return best
}
