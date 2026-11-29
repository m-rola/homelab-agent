package check

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// Disk fails when the filesystem holding Path is fuller than MaxPercent.
type Disk struct {
	Path       string
	MaxPercent float64
}

func (d Disk) ID() string   { return "disk:" + d.Path }
func (d Disk) Name() string { return "Disk " + d.Path }

func (d Disk) Run(context.Context) Result {
	var st syscall.Statfs_t
	if err := syscall.Statfs(d.Path, &st); err != nil {
		return broken(d, err)
	}
	total := float64(st.Blocks) * float64(st.Bsize)
	avail := float64(st.Bavail) * float64(st.Bsize)
	free := float64(st.Bfree) * float64(st.Bsize)
	if total == 0 {
		return broken(d, errors.New("filesystem reports zero size"))
	}
	used := total - free
	// same formula as df: used / (used + available to unprivileged users)
	pct := 100 * used / (used + avail)
	msg := fmt.Sprintf("%.0f%% used (%s free of %s)", pct, human(avail), human(total))
	if pct >= d.MaxPercent {
		return fail(d, "%s, threshold %.0f%%", msg, d.MaxPercent)
	}
	return ok(d, "%s", msg)
}

// Temperature reads a Linux thermal zone (millidegrees Celsius).
type Temperature struct {
	Path       string
	MaxCelsius float64
}

func (t Temperature) ID() string   { return "temperature" }
func (t Temperature) Name() string { return "CPU temperature" }

func (t Temperature) Run(context.Context) Result {
	raw, err := os.ReadFile(t.Path)
	if err != nil {
		return broken(t, err)
	}
	milli, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
	if err != nil {
		return broken(t, fmt.Errorf("parse %s: %w", t.Path, err))
	}
	c := milli / 1000
	if c >= t.MaxCelsius {
		return fail(t, "%.1f°C, threshold %.0f°C", c, t.MaxCelsius)
	}
	return ok(t, "%.1f°C", c)
}

// Load compares the 1-minute load average per CPU with a threshold.
type Load struct {
	MaxPerCPU float64
	Path      string // default /proc/loadavg (tests point it elsewhere)
	CPUs      int    // default runtime.NumCPU()
}

func (l Load) ID() string   { return "load" }
func (l Load) Name() string { return "Load" }

func (l Load) Run(context.Context) Result {
	path, cpus := l.Path, l.CPUs
	if path == "" {
		path = "/proc/loadavg"
	}
	if cpus == 0 {
		cpus = runtime.NumCPU()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return broken(l, err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 3 {
		return broken(l, fmt.Errorf("unexpected %s: %q", path, raw))
	}
	load1, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return broken(l, err)
	}
	per := load1 / float64(cpus)
	msg := fmt.Sprintf("%s %s %s (%d CPUs)", fields[0], fields[1], fields[2], cpus)
	if per >= l.MaxPerCPU {
		return fail(l, "%s, %.2f per CPU, threshold %.2f", msg, per, l.MaxPerCPU)
	}
	return ok(l, "%s", msg)
}

// RebootRequired fails while Debian/Ubuntu asks for a reboot after an update.
type RebootRequired struct {
	Path string // default /var/run/reboot-required
}

func (r RebootRequired) ID() string   { return "reboot-required" }
func (r RebootRequired) Name() string { return "Reboot" }

func (r RebootRequired) Run(context.Context) Result {
	path := r.Path
	if path == "" {
		path = "/var/run/reboot-required"
	}
	if _, err := os.Stat(path); err == nil {
		return fail(r, "reboot required after an update (sudo reboot)")
	} else if !errors.Is(err, os.ErrNotExist) {
		return broken(r, err)
	}
	return ok(r, "not needed")
}

// Interface fails when a network interface is missing, down or has no address
// (for Tailscale: tailscale0 disappears when the daemon is stopped or logged out).
type Interface struct {
	Iface string
	// lookup is replaced in tests
	lookup func(string) (up bool, addrs int, err error)
}

func (i Interface) ID() string   { return "interface:" + i.Iface }
func (i Interface) Name() string { return "Interface " + i.Iface }

func (i Interface) Run(context.Context) Result {
	look := i.lookup
	if look == nil {
		look = systemInterface
	}
	up, addrs, err := look(i.Iface)
	switch {
	case err != nil:
		return fail(i, "missing: %v", err)
	case !up:
		return fail(i, "down")
	case addrs == 0:
		return fail(i, "up but without an address")
	}
	return ok(i, "up, %d address(es)", addrs)
}

func systemInterface(name string) (bool, int, error) {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return false, 0, err
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return false, 0, err
	}
	return ifc.Flags&net.FlagUp != 0, len(addrs), nil
}

func human(bytes float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for bytes >= 1024 && i < len(units)-1 {
		bytes /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", bytes, units[i])
}

// staUnsync is the kernel's "clock not synchronised" status bit (STA_UNSYNC in <sys/timex.h>).
// NTP daemons (chrony, systemd-timesyncd, ntpd) clear it while the clock is disciplined;
// timedatectl's "System clock synchronized" reads the same bit.
const staUnsync = 0x0040

// TimeSync fails when the kernel reports the clock as not synchronised by NTP, or when the
// estimated error is larger than MaxErrorMs. Reading it needs no privileges.
type TimeSync struct {
	MaxErrorMs float64
	// adjtimex is replaced in tests: returns kernel status bits and the estimated error in µs
	adjtimex func() (status int32, estErrorUs int64, err error)
}

func (t TimeSync) ID() string   { return "time-sync" }
func (t TimeSync) Name() string { return "Clock" }

func (t TimeSync) Run(context.Context) Result {
	read := t.adjtimex
	if read == nil {
		read = kernelTime
	}
	status, estErr, err := read()
	if err != nil {
		return broken(t, err)
	}
	if status&staUnsync != 0 {
		return fail(t, "not synchronised by NTP (is chrony / systemd-timesyncd running and getting replies?)")
	}
	errMs := float64(estErr) / 1000
	if t.MaxErrorMs > 0 && errMs > t.MaxErrorMs {
		return fail(t, "synchronised, but estimated error %.1f ms > %.0f ms", errMs, t.MaxErrorMs)
	}
	return ok(t, "synchronised (estimated error %.1f ms)", errMs)
}

func kernelTime() (int32, int64, error) {
	var tx syscall.Timex // Modes = 0: read only
	if _, err := syscall.Adjtimex(&tx); err != nil {
		return 0, 0, err
	}
	return tx.Status, int64(tx.Esterror), nil
}
