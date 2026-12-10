package outbound

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func processListeners(pid int, ports map[int]bool) (bool, error) {
	root := filepath.Join("/proc", strconv.Itoa(pid))
	files, err := os.ReadDir(filepath.Join(root, "fd"))
	if err != nil {
		return false, err
	}
	owned := map[string]bool{}
	for _, f := range files {
		link, err := os.Readlink(filepath.Join(root, "fd", f.Name()))
		if err == nil && strings.HasPrefix(link, "socket:[") {
			owned[link] = true
		}
	}
	table, err := os.ReadFile(filepath.Join(root, "net", "tcp"))
	if err != nil {
		return false, err
	}
	listening := map[int]bool{}
	for _, line := range strings.Split(string(table), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[3] != "0A" || !owned["socket:["+fields[9]+"]"] {
			continue
		}
		addr, port, ok := strings.Cut(fields[1], ":")
		if !ok || addr != "0100007F" {
			continue
		}
		n, err := strconv.ParseUint(port, 16, 16)
		if err != nil {
			return false, fmt.Errorf("invalid listener port")
		}
		listening[int(n)] = true
	}
	for p := range ports {
		if !listening[p] {
			return false, nil
		}
	}
	return true, nil
}
