package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type SysInfo struct {
	OS      string   `json:"os"`
	Kernel  string   `json:"kernel,omitempty"`
	Arch    string   `json:"arch"`
	CPU     string   `json:"cpu"`
	Threads int      `json:"threads"`
	MHz     int      `json:"mhz,omitempty"`
	Flags   []string `json:"flags,omitempty"`
	Virt    string   `json:"virt,omitempty"`
	Model   string   `json:"model,omitempty"` // DMI: «Standard PC (Q35 + ICH9, 2009)», «Hetzner vServer»…
	RAMMB   int      `json:"ram_mb,omitempty"`
	SwapMB  int      `json:"swap_mb"`
	DiskGB  int      `json:"disk_gb,omitempty"`
	FS      string   `json:"fs,omitempty"`
	UptimeH int      `json:"uptime_h,omitempty"`
}

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// интересные флаги процессора: что ускоряет VPN, TLS и сжатие
var cpuFlags = []string{"aes", "avx2", "avx512f", "sha_ni", "vaes", "pclmulqdq"}

func sysInfo(dir string) SysInfo {
	s := SysInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, Threads: runtime.NumCPU()}
	if runtime.GOOS != "linux" {
		s.CPU = cpuNameFallback()
		return s
	}
	for _, l := range strings.Split(readFile("/etc/os-release"), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			s.OS = strings.Trim(v, `"`)
		}
	}
	s.Kernel = strings.Fields(readFile("/proc/sys/kernel/osrelease") + " ")[0]
	flags := map[string]bool{}
	var board, part string
	for _, l := range strings.Split(readFile("/proc/cpuinfo"), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "model name", "cpu model":
			if s.CPU == "" {
				s.CPU = v
			}
		case "Model": // ARM: это плата, а не процессор
			board = v
		case "CPU part":
			if part == "" {
				part = v
			}
		case "cpu MHz":
			if s.MHz == 0 {
				f, _ := strconv.ParseFloat(v, 64)
				s.MHz = int(f)
			}
		case "flags", "Features":
			if len(flags) == 0 {
				for _, f := range strings.Fields(v) {
					flags[f] = true
				}
			}
		}
	}
	if flags["sha"] || flags["sha2"] { // ARM
		flags["sha_ni"] = true
	}
	for _, f := range cpuFlags {
		if flags[f] {
			s.Flags = append(s.Flags, f)
		}
	}
	if s.CPU == "" {
		s.CPU = armParts[strings.ToLower(part)]
	}
	if s.CPU == "" {
		s.CPU = cpuNameFallback()
	}
	s.Virt = detectVirt(flags["hypervisor"])
	s.Model = strings.TrimSpace(strings.Join(uniq(readFile("/sys/class/dmi/id/sys_vendor"), readFile("/sys/class/dmi/id/product_name")), " "))
	if s.Model == "" {
		s.Model = board
	}
	for _, l := range strings.Split(readFile("/proc/meminfo"), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		kb, _ := strconv.Atoi(f[1])
		switch f[0] {
		case "MemTotal:":
			s.RAMMB = kb / 1024
		case "SwapTotal:":
			s.SwapMB = kb / 1024
		}
	}
	if up := strings.Fields(readFile("/proc/uptime") + " "); len(up) > 0 {
		f, _ := strconv.ParseFloat(up[0], 64)
		s.UptimeH = int(f / 3600)
	}
	s.DiskGB, s.FS = diskOf(dir)
	return s
}

// ARM в /proc/cpuinfo имени не пишет, только номер ядра
var armParts = map[string]string{
	"0xd03": "ARM Cortex-A53", "0xd04": "ARM Cortex-A35", "0xd05": "ARM Cortex-A55", "0xd07": "ARM Cortex-A57",
	"0xd08": "ARM Cortex-A72", "0xd09": "ARM Cortex-A73", "0xd0a": "ARM Cortex-A75", "0xd0b": "ARM Cortex-A76",
	"0xd0c": "ARM Neoverse N1", "0xd0d": "ARM Cortex-A77", "0xd40": "ARM Neoverse V1", "0xd41": "ARM Cortex-A78",
	"0xd49": "ARM Neoverse N2", "0xd4f": "ARM Neoverse V2", "0xd8e": "ARM Neoverse N3", "0xd84": "ARM Neoverse V3",
	"0xac3": "Ampere-1", "0xac4": "Ampere-1A",
}

func uniq(xs ...string) []string {
	var out []string
	for _, x := range xs {
		if x != "" && !strings.Contains(strings.Join(out, " "), x) {
			out = append(out, x)
		}
	}
	return out
}

func cpuNameFallback() string {
	switch runtime.GOOS {
	case "darwin":
		if b, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			return strings.TrimSpace(string(b))
		}
	case "windows":
		// «Intel64 Family 6 Model 191…» малоинформативно, настоящее имя лежит в реестре
		if b, err := exec.Command("reg", "query", `HKLM\HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "/v", "ProcessorNameString").Output(); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if _, v, ok := strings.Cut(l, "REG_SZ"); ok && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
		}
		if v := os.Getenv("PROCESSOR_IDENTIFIER"); v != "" {
			return v
		}
	}
	return runtime.GOARCH
}

func detectVirt(hv bool) string {
	if b, err := exec.Command("systemd-detect-virt").Output(); err == nil {
		if v := strings.TrimSpace(string(b)); v != "" {
			return v // none, kvm, lxc, openvz, microsoft, xen, vmware…
		}
	}
	switch {
	case fileExists("/proc/user_beancounters"):
		return "openvz"
	case fileExists("/.dockerenv"):
		return "docker"
	case strings.Contains(readFile("/proc/1/cgroup"), "lxc"):
		return "lxc"
	case fileExists("/proc/xen"):
		return "xen"
	case hv:
		return "vm"
	}
	return "none"
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// mountOf ищет в /proc/mounts самую длинную точку монтирования, под которой лежит dir.
func mountOf(dir string) (fs string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return ""
	}
	defer f.Close()
	best := -1
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Fields(sc.Text())
		if len(p) < 3 {
			continue
		}
		mp := strings.ReplaceAll(p[1], `\040`, " ")
		if (abs == mp || strings.HasPrefix(abs, strings.TrimRight(mp, "/")+"/")) && len(mp) >= best { // поздние строки перекрывают ранние (autofs → ext4)
			best, fs = len(mp), p[2]
		}
	}
	return fs
}

// ---------- /proc/stat ----------

type cpuStat struct{ total, steal uint64 }

func readCPUStat() (cpuStat, bool) {
	l, _, _ := strings.Cut(readFile("/proc/stat"), "\n")
	f := strings.Fields(l)
	if len(f) < 9 || f[0] != "cpu" {
		return cpuStat{}, false
	}
	var st cpuStat
	for i, x := range f[1:] {
		if i >= 8 { // guest и guest_nice уже входят в user
			break
		}
		v, _ := strconv.ParseUint(x, 10, 64)
		st.total += v
		if i == 7 {
			st.steal = v
		}
	}
	return st, true
}

func stealPct(a, b cpuStat) float64 {
	dt := float64(b.total - a.total)
	if dt <= 0 {
		return 0
	}
	return 100 * float64(b.steal-a.steal) / dt
}
