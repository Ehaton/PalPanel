//go:build linux

package server

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// findProcess scans /proc for a process whose name matches. The kernel truncates
// comm to 15 characters, so long names are compared on that prefix.
func findProcess(name string) (*Proc, error) {
	if name == "" {
		return nil, nil
	}
	want := name
	if len(want) > 15 {
		want = want[:15]
	}
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join("/proc", d.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != want {
			continue
		}
		return &Proc{PID: pid, StartedAt: startTime(pid), MemoryMB: rssMB(pid)}, nil
	}
	return nil, nil
}

func startTime(pid int) time.Time {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return time.Time{}
	}
	// Fields after the ")" that closes comm; starttime is field 22 overall (index 19 here)
	s := string(stat)
	f := strings.Fields(s[strings.LastIndex(s, ")")+1:])
	if len(f) < 20 {
		return time.Time{}
	}
	ticks, _ := strconv.ParseInt(f[19], 10, 64)
	boot := bootTime()
	if boot.IsZero() {
		return time.Time{}
	}
	const clkTck = 100 // USER_HZ on every mainstream Linux build
	return boot.Add(time.Duration(ticks) * time.Second / clkTck)
}

func bootTime() time.Time {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "btime "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return time.Unix(n, 0)
		}
	}
	return time.Time{}
}

func rssMB(pid int) int {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kb, _ := strconv.Atoi(strings.Fields(v)[0])
			return kb / 1024
		}
	}
	return 0
}

func killPID(ctx context.Context, pid int) { syscall.Kill(pid, syscall.SIGKILL) }

// udpListening reads /proc/net/udp{,6}; local_address is "ADDR:PORT" with the port in hex.
func udpListening(port int) (bool, bool) {
	hexPort := strings.ToUpper(strconv.FormatInt(int64(port), 16))
	for len(hexPort) < 4 {
		hexPort = "0" + hexPort
	}
	supported := false
	for _, file := range []string{"/proc/net/udp", "/proc/net/udp6"} {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		supported = true
		for _, line := range strings.Split(string(data), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) > 1 && strings.HasSuffix(f[1], ":"+hexPort) {
				return true, true
			}
		}
	}
	return false, supported
}
