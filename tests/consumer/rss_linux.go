package main

import (
	"os"
	"strconv"
	"strings"
)

func rss() int64 {
	b, e := os.ReadFile("/proc/self/status")
	if e != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			n, _ := strconv.ParseInt(strings.Fields(line)[1], 10, 64)
			return n * 1024
		}
	}
	return -1
}
