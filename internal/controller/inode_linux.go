//go:build linux

package controller

import (
	"fmt"
	"syscall"
)

func getCgroupID(cgroupPath string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(cgroupPath, &st); err != nil {
		return 0, fmt.Errorf("stat %s: %w", cgroupPath, err)
	}
	return st.Ino, nil
}
