//go:build !windows

package main

import (
	"log"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func cpuFast() bool {
	b, _ := os.ReadFile("/proc/cpuinfo")
	s := string(b)
	if runtime.GOARCH == "arm64" {
		return strings.Contains(s, "asimddp") && strings.Contains(s, "asimdhp")
	}
	return strings.Contains(s, "avx2")
}

func memInfo() (total, free uint64) {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		n, _ := strconv.ParseUint(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			total = n * 1024
		case "MemAvailable:":
			free = n * 1024
		}
	}
	return
}

func powerInfo() (int, bool) { return -1, true } // the Android app reports its own battery

func runChild(cmd *exec.Cmd, started func(error)) error {
	runtime.LockOSThread() // Pdeathsig follows the starting thread
	defer runtime.UnlockOSThread()
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	err := cmd.Start()
	started(err)
	if err != nil {
		return err
	}
	return cmd.Wait()
}

func openWindow(url, _ string) bool { exec.Command("xdg-open", url).Start(); return false }

func fatalBox(msg string) { log.Print(msg); os.Exit(1) }

func openURL(u string) { exec.Command("xdg-open", u).Start() }

func diskFree(dir string) int64 {
	var s syscall.Statfs_t
	if syscall.Statfs(dir, &s) != nil {
		return -1
	}
	return int64(s.Bavail) * int64(s.Bsize)
}
