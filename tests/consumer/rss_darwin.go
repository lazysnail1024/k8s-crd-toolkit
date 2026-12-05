package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func rss() int64 {
	if b, e := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output(); e == nil {
		if n, e := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); e == nil {
			return n * 1024
		}
	}
	return -1
}
