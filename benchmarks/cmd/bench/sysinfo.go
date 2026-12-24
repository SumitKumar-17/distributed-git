package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func cmdOut(dir string, name string, args ...string) string {
	c := exec.Command(name, args...)
	c.Dir = dir
	b, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func meminfoMB(key string) int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), key+":") {
			fs := strings.Fields(sc.Text())
			if len(fs) >= 2 {
				kb, _ := strconv.ParseInt(fs[1], 10, 64)
				return kb / 1024
			}
		}
	}
	return 0
}

func collectMeta(repoRoot, workdir string) Meta {
	m := Meta{
		GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		GitVersion: strings.TrimPrefix(cmdOut("", "git", "--version"), "git version "),
		CPUCores:   runtime.NumCPU(),
		RAMTotalMB: meminfoMB("MemTotal"), RAMAvailableMB: meminfoMB("MemAvailable"),
		Kernel: readFile("/proc/sys/kernel/osrelease"),
	}
	m.GitCommit = cmdOut(repoRoot, "git", "rev-parse", "HEAD")
	st := cmdOut(repoRoot, "git", "status", "--porcelain")
	for _, l := range strings.Split(st, "\n") {
		if len(l) > 3 {
			p := strings.TrimSpace(l[2:])
			// Our own outputs (results written by earlier steps of a run, scratch) do not make the code under test dirty.
			if strings.HasPrefix(p, "benchmarks/results") || strings.HasPrefix(p, "benchmarks/.work") {
				continue
			}
			m.GitDirtyPaths = append(m.GitDirtyPaths, p)
		}
	}
	m.GitDirty = len(m.GitDirtyPaths) > 0
	if len(m.GitDirtyPaths) > 50 {
		m.GitDirtyPaths = m.GitDirtyPaths[:50]
	}
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, l := range bytes.Split(b, []byte("\n")) {
			if bytes.HasPrefix(l, []byte("model name")) {
				if i := bytes.IndexByte(l, ':'); i >= 0 {
					m.CPUModel = strings.TrimSpace(string(l[i+1:]))
				}
				break
			}
		}
	}
	if f := strings.Fields(readFile("/proc/loadavg")); len(f) > 0 {
		m.Load1, _ = strconv.ParseFloat(f[0], 64)
	}
	m.WorkdirFS, m.WorkdirDevice, m.DiskType, m.DiskModel = diskInfo(workdir)
	return m
}

// diskInfo finds the mount holding dir via /proc/self/mountinfo and, when it
// is a block device, reads the rotational flag from sysfs.
func diskInfo(dir string) (fsType, dev, kind, model string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "unknown", "", "unknown", ""
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "unknown", "", "unknown", ""
	}
	defer f.Close()
	best := -1
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		sep := -1
		for i, v := range fs {
			if v == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || len(fs) < sep+3 {
			continue
		}
		mp := fs[4]
		if (abs == mp || strings.HasPrefix(abs, strings.TrimSuffix(mp, "/")+"/") || mp == "/") && len(mp) > best {
			best = len(mp)
			fsType, dev = fs[sep+1], fs[sep+2]
		}
	}
	kind = "unknown"
	switch fsType {
	case "tmpfs", "ramfs", "overlay":
		kind = fsType + " (not a block device)"
		return
	}
	name := filepath.Base(dev)
	base := name
	if _, err := os.Stat("/sys/block/" + name); err != nil {
		if p, err := os.Readlink("/sys/class/block/" + name); err == nil {
			base = filepath.Base(filepath.Dir(p))
		}
	}
	switch readFile("/sys/block/" + base + "/queue/rotational") {
	case "0":
		kind = "ssd/nvme (non-rotational)"
	case "1":
		kind = "hdd (rotational)"
	}
	model = readFile("/sys/block/" + base + "/device/model")
	return
}

// ---- process resource accounting ----

type procIO struct{ rchar, wchar, readBytes, writeBytes int64 }

func readProcIO() procIO {
	var p procIO
	for _, l := range strings.Split(readFile("/proc/self/io"), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		switch k {
		case "rchar":
			p.rchar = n
		case "wchar":
			p.wchar = n
		case "read_bytes":
			p.readBytes = n
		case "write_bytes":
			p.writeBytes = n
		}
	}
	return p
}

func rssMB() float64 {
	for _, l := range strings.Split(readFile("/proc/self/status"), "\n") {
		if strings.HasPrefix(l, "VmRSS:") {
			f := strings.Fields(l)
			if len(f) >= 2 {
				kb, _ := strconv.ParseFloat(f[1], 64)
				return kb / 1024
			}
		}
	}
	return 0
}

func tvMS(t syscall.Timeval) float64 { return float64(t.Sec)*1000 + float64(t.Usec)/1000 }

func loadAvg() float64 {
	if f := strings.Fields(readFile("/proc/loadavg")); len(f) > 0 {
		v, _ := strconv.ParseFloat(f[0], 64)
		return v
	}
	return 0
}

// markContention applies the policy: 1 minute load above 4 means exploratory.
func markContention(m *Meta) {
	m.Load1End = loadAvg()
	mx := m.Load1
	if m.Load1End > mx {
		mx = m.Load1End
	}
	if mx > 4 {
		m.Exploratory = true
		m.ExploratoryReason = fmt.Sprintf("1 minute load average was %.1f at start and %.1f at end on %d cores (threshold 4): other processes competed for CPU, treat as exploratory", m.Load1, m.Load1End, m.CPUCores)
	}
}
