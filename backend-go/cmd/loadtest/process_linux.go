//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

var ticks = sync.OnceValue(func() float64 {
	raw, _ := exec.Command("getconf", "CLK_TCK").Output()
	n, _ := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
	return n
})

func sample(pid int) (usage, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return usage{}, err
	}
	// Fields after the command name start at field 3 (state).
	f := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	if len(f) < 22 || ticks() <= 0 {
		return usage{}, fmt.Errorf("cannot read /proc process counters or CLK_TCK")
	}
	user, e1 := strconv.ParseFloat(f[11], 64)
	kernel, e2 := strconv.ParseFloat(f[12], 64)
	pages, e3 := strconv.ParseUint(f[21], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return usage{}, fmt.Errorf("invalid /proc process counters")
	}
	return usage{seconds: (user + kernel) / ticks(), rss: pages * uint64(os.Getpagesize())}, nil
}
