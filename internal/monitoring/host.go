package monitoring

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type hostCollector struct {
	filesystem func(string) (filesystemStats, error)
	proc, root string
	previous   time.Time
	cpu, idle  uint64
	net        map[string][2]uint64
	disks      map[string][2]uint64
}

func number(s string) uint64 { n, _ := strconv.ParseUint(s, 10, 64); return n }
func rate(now, old uint64, elapsed float64) float64 {
	if now < old || elapsed <= 0 {
		return 0
	}
	return float64(now-old) / elapsed
}
func (c *hostCollector) collect() (Host, error) {
	var h Host
	now := time.Now()
	elapsed := now.Sub(c.previous).Seconds()
	b, err := os.ReadFile(filepath.Join(c.proc, "stat"))
	if err != nil {
		return h, err
	}
	var total, idle uint64
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if f[0] == "cpu" {
			for i := 1; i < len(f) && i <= 8; i++ {
				total += number(f[i])
			}
			if len(f) > 5 {
				idle = number(f[4]) + number(f[5])
			}
		} else if strings.HasPrefix(f[0], "cpu") {
			h.CPUs++
		}
	}
	if !c.previous.IsZero() && total > c.cpu && idle >= c.idle {
		v := 100 * (1 - float64(idle-c.idle)/float64(total-c.cpu))
		if v >= 0 && v <= 100 {
			h.CPU = &v
		}
	}
	b, err = os.ReadFile(filepath.Join(c.proc, "meminfo"))
	if err != nil {
		return h, err
	}
	mem := map[string]uint64{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 {
			mem[strings.TrimSuffix(f[0], ":")] = number(f[1]) * 1024
		}
	}
	h.MemoryTotal = mem["MemTotal"]
	available, hasAvailable := mem["MemAvailable"]
	if !hasAvailable {
		available = mem["MemFree"] + mem["Buffers"] + mem["Cached"]
	}
	if available <= h.MemoryTotal {
		h.MemoryUsed = h.MemoryTotal - available
	}
	h.SwapTotal = mem["SwapTotal"]
	if mem["SwapFree"] <= h.SwapTotal {
		h.SwapUsed = h.SwapTotal - mem["SwapFree"]
	}
	b, err = os.ReadFile(filepath.Join(c.proc, "uptime"))
	if err != nil {
		return h, err
	}
	f := strings.Fields(string(b))
	if len(f) > 0 {
		h.Uptime, _ = strconv.ParseFloat(f[0], 64)
	}
	b, err = os.ReadFile(filepath.Join(c.proc, "loadavg"))
	if err != nil {
		return h, err
	}
	f = strings.Fields(string(b))
	for i := 0; i < 3 && i < len(f); i++ {
		v, _ := strconv.ParseFloat(f[i], 64)
		h.Load = append(h.Load, v)
	}
	b, err = os.ReadFile(filepath.Join(c.proc, "1/net/dev"))
	if err != nil {
		return h, err
	}
	nextNet := map[string][2]uint64{}
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "vxlan") {
			continue
		}
		f := strings.Fields(parts[1])
		if len(f) < 16 {
			continue
		}
		rx, tx := number(f[0]), number(f[8])
		n := Network{Name: name, RX: rx, TX: tx}
		if old, ok := c.net[name]; ok {
			n.RXRate = rate(rx, old[0], elapsed)
			n.TXRate = rate(tx, old[1], elapsed)
		}
		h.Networks = append(h.Networks, n)
		nextNet[name] = [2]uint64{rx, tx}
	}
	b, err = os.ReadFile(filepath.Join(c.proc, "diskstats"))
	if err != nil {
		return h, err
	}
	nextDisks := map[string][2]uint64{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 14 {
			continue
		}
		name := f[2]
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") {
			continue
		}
		r, w := number(f[5])*512, number(f[9])*512
		d := DiskIO{Name: name}
		if old, ok := c.disks[name]; ok {
			d.ReadRate = rate(r, old[0], elapsed)
			d.WriteRate = rate(w, old[1], elapsed)
		}
		nextDisks[name] = [2]uint64{r, w}
		h.Disks = append(h.Disks, d)
	}
	b, err = os.ReadFile(filepath.Join(c.proc, "1/mounts"))
	if err != nil {
		return h, err
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		switch f[2] {
		case "ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs", "overlay":
		default:
			continue
		}
		mount := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(f[1])
		if strings.HasPrefix(mount, "/var/lib/docker/") || strings.HasPrefix(mount, "/run/") || strings.HasPrefix(mount, "/snap/") || seen[mount] {
			continue
		}
		seen[mount] = true
		readFS := c.filesystem
		if readFS == nil {
			readFS = filesystemUsage
		}
		st, err := readFS(filepath.Join(c.root, mount))
		if err != nil {
			continue
		}
		h.Filesystems = append(h.Filesystems, Filesystem{Mount: mount, Total: st.Total, Available: st.Available, Used: st.Used, Inodes: st.Inodes, InodesFree: st.InodesFree})
	}
	if len(h.Filesystems) == 0 {
		return h, fmt.Errorf("host filesystems could not be read")
	}
	c.previous, c.cpu, c.idle, c.net, c.disks = now, total, idle, nextNet, nextDisks
	return h, nil
}
