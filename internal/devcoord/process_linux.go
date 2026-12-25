package devcoord

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func groupEnded(group int, killed error) bool {
	if isGone(killed) {
		return true
	}
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil || len(stats) == 0 {
		return false
	}
	for _, path := range stats {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		text := string(data)
		fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
		if len(fields) > 2 && fields[2] == strconv.Itoa(group) && !strings.Contains("ZXx", fields[0]) {
			return false
		}
	}
	return true
}
