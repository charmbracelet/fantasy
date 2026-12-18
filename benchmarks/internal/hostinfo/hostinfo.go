// Package hostinfo describes the machine and source tree a measurement
// came from, so a number never travels without its conditions.
package hostinfo

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// Load returns the 1-minute load average, or -1 when unknown.
func Load() float64 {
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				return v
			}
		}
	}
	if out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output(); err == nil {
		if f := strings.Fields(strings.Trim(strings.TrimSpace(string(out)), "{}")); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				return v
			}
		}
	}
	return -1
}

func cmd(dir string, name string, args ...string) string {
	c := exec.Command(name, args...)
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Revision identifies the source tree at dir: the jj change and commit of
// the working copy (read with --ignore-working-copy, so nothing is
// snapshotted) or the git commit, plus whether files differ from it.
func Revision(dir string) string {
	if out := cmd(dir, "jj", "--ignore-working-copy", "log", "--no-graph", "-r", "@",
		"-T", `change_id.short(12) ++ " " ++ commit_id.short(12) ++ " " ++ if(empty, "empty", "modified") ++ " " ++ bookmarks`); out != "" {
		return "jj " + out
	}
	if out := cmd(dir, "git", "rev-parse", "--short=12", "HEAD"); out != "" {
		if cmd(dir, "git", "status", "--porcelain") != "" {
			out += " (dirty)"
		}
		return "git " + out
	}
	return "unknown"
}

// Env lists the conditions that move benchmark numbers.
func Env() []string {
	cpu := runtime.GOARCH
	if out := cmd("", "sysctl", "-n", "machdep.cpu.brand_string"); out != "" {
		cpu = out
	} else if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range strings.SplitSeq(string(b), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				cpu = strings.TrimSpace(v)
				break
			}
		}
	}
	out := []string{
		"CPU: " + cpu + " (" + strconv.Itoa(runtime.NumCPU()) + " logical, GOMAXPROCS " + strconv.Itoa(runtime.GOMAXPROCS(0)) + ")",
		"OS/arch: " + runtime.GOOS + "/" + runtime.GOARCH,
		"Go: " + runtime.Version(),
		"Load (1 min): " + strconv.FormatFloat(Load(), 'f', 2, 64),
	}
	for _, k := range []string{"GOGC", "GOMEMLIMIT", "GODEBUG", "GOAMD64", "GOARM64", "GOFLAGS"} {
		if v := os.Getenv(k); v != "" {
			out = append(out, k+"="+v)
		}
	}
	if p := cmd("", "pmset", "-g", "ps"); p != "" {
		if i := strings.Index(p, "'"); i >= 0 {
			if j := strings.Index(p[i+1:], "'"); j >= 0 {
				out = append(out, "Power: "+p[i+1:i+1+j])
			}
		}
	}
	// Newer macOS prints only "powermode" (0 automatic, 1 low power, 2
	// high power); older releases print "lowpowermode" (0 or 1).
	for line := range strings.SplitSeq(cmd("", "pmset", "-g"), "\n") {
		if f := strings.Fields(line); len(f) == 2 && (f[0] == "powermode" || f[0] == "lowpowermode") {
			out = append(out, "pmset "+f[0]+": "+f[1])
		}
	}
	if t := cmd("", "pmset", "-g", "therm"); t != "" {
		out = append(out, "pmset -g therm: "+strings.Join(strings.Fields(strings.ReplaceAll(t, "\n", "; ")), " "))
	}
	return out
}
