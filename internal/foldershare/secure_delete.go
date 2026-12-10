package foldershare

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	secureNotRequested = "not-requested"
	securePerformed    = "performed"
	secureNotEffective = "not-effective"
	secureNotAvailable = "not-available"
	secureSkipped      = "skipped"
)

// classifyPath reports rotational, ssd, cow, or unknown for the disk under path.
var classifyPath = classifyPathOS

// DeleteFolder removes root and everything inside it. On a spinning disk that
// is not copy-on-write, file bytes are overwritten first. SSDs and ZFS, btrfs,
// and APFS cannot make that overwrite stick, so the result says not-effective
// instead of claiming the data is gone.
func DeleteFolder(root string) (status, detail string) {
	root = filepath.Clean(strings.TrimSpace(root))
	if root == "" || root == "/" || root == "." {
		return secureSkipped, "refusing to delete that path"
	}
	info, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return secureSkipped, "folder is not on this disk"
		}
		return secureSkipped, err.Error()
	}
	if !info.IsDir() {
		return secureSkipped, "path is not a directory"
	}
	switch classifyPath(root) {
	case "rotational":
		if err := overwriteTree(root); err != nil {
			_ = os.RemoveAll(root)
			return secureNotAvailable, err.Error()
		}
		if err := os.RemoveAll(root); err != nil {
			return secureSkipped, err.Error()
		}
		return securePerformed, "overwrote file data before unlink"
	case "ssd":
		if err := os.RemoveAll(root); err != nil {
			return secureSkipped, err.Error()
		}
		return secureNotEffective, "this disk is an SSD, so overwriting does not erase the old data"
	case "cow":
		if err := os.RemoveAll(root); err != nil {
			return secureSkipped, err.Error()
		}
		return secureNotEffective, "this filesystem is copy-on-write, so overwriting does not erase the old data"
	default:
		if err := os.RemoveAll(root); err != nil {
			return secureSkipped, err.Error()
		}
		return secureNotAvailable, "the disk type could not be determined, so file data was not overwritten"
	}
}

func overwriteTree(root string) error {
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.Size() > 32<<20 {
			return errors.New("a file is too large to overwrite in place")
		}
		return overwriteFile(path, info.Size())
	})
}

func overwriteFile(path string, size int64) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	buf := make([]byte, 32*1024)
	var written int64
	for written < size {
		n := int64(len(buf))
		if remain := size - written; remain < n {
			n = remain
		}
		if _, err := file.Write(buf[:n]); err != nil {
			return err
		}
		written += n
	}
	return file.Sync()
}

func classifyPathOS(path string) string {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err == nil {
		switch stat.Type {
		case 0x9123683E, 0x2fc12fc1, 0x42535041:
			return "cow"
		}
	}
	device := mountDevice(path)
	if device == "" {
		return "unknown"
	}
	base := filepath.Base(device)
	base = strings.TrimRight(base, "0123456789")
	data, err := os.ReadFile("/sys/block/" + base + "/queue/rotational")
	if err != nil {
		return "unknown"
	}
	if strings.TrimSpace(string(data)) == "0" {
		return "ssd"
	}
	if strings.TrimSpace(string(data)) == "1" {
		return "rotational"
	}
	return "unknown"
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
		if clean != point && !strings.HasPrefix(clean, point+"/") && !(point == "/" && bestLen < 0) {
			if point != "/" || len(point) <= bestLen {
				continue
			}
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
