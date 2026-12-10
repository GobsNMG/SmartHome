package monitor

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// SerialStatus summarizes the Arduino serial link state for diagnostics.
type SerialStatus struct {
	Connected bool   `json:"connected"`
	Online    bool   `json:"online"`
	Port      string `json:"port"`
	SigMode   string `json:"sig_mode"`
	Seq       uint32 `json:"seq"`
}

// Snapshot holds host, backend, and serial diagnostics. Metrics that are
// unavailable on the current platform (e.g. CPU thermal zone on WSL) are
// explicitly marked with *Available = false and nil values, never fabricated.
type Snapshot struct {
	BackendStatus     string       `json:"backend_status"`
	Env               string       `json:"env"`
	Sim               bool         `json:"sim"`
	UptimeSeconds     int64        `json:"uptime_seconds"`
	HostUptimeSeconds *int64       `json:"host_uptime_seconds"`
	HostUptimeAvail   bool         `json:"host_uptime_available"`
	CPUCores          int          `json:"cpu_cores"`
	Goroutines        int          `json:"goroutines"`
	Load1m            *float64     `json:"load_1m"`
	LoadAvailable     bool         `json:"load_available"`
	CPUTempC          *float64     `json:"cpu_temp_c"`
	CPUTempAvailable  bool         `json:"cpu_temp_available"`
	MemTotalMB        *float64     `json:"memory_total_mb"`
	MemUsedMB         *float64     `json:"memory_used_mb"`
	MemUsedPct        *float64     `json:"memory_used_pct"`
	MemAvailable      bool         `json:"memory_available"`
	DiskTotalGB       *float64     `json:"disk_total_gb"`
	DiskUsedGB        *float64     `json:"disk_used_gb"`
	DiskUsedPct       *float64     `json:"disk_used_pct"`
	DiskAvailable     bool         `json:"disk_available"`
	SSEClients        int          `json:"sse_clients"`
	CameraStreams     int          `json:"camera_streams"`
	Serial            SerialStatus `json:"serial"`
}

// Collector gathers basic Raspberry Pi / Linux host and backend metrics.
type Collector struct {
	startedAt   time.Time
	env         string
	sim         bool
	dataDir     string
	thermalPath string
	meminfoPath string
	loadavgPath string
	uptimePath  string
}

func NewCollector(env string, sim bool, dataDir string) *Collector {
	return &Collector{
		startedAt:   time.Now().UTC(),
		env:         env,
		sim:         sim,
		dataDir:     dataDir,
		thermalPath: "/sys/class/thermal/thermal_zone0/temp",
		meminfoPath: "/proc/meminfo",
		loadavgPath: "/proc/loadavg",
		uptimePath:  "/proc/uptime",
	}
}

// Collect gathers a current snapshot without inventing unavailable metrics.
func (c *Collector) Collect(sseClients, cameraStreams int, serial SerialStatus) Snapshot {
	snap := Snapshot{
		BackendStatus: "ok",
		Env:           c.env,
		Sim:           c.sim,
		UptimeSeconds: int64(time.Since(c.startedAt).Seconds()),
		CPUCores:      runtime.NumCPU(),
		Goroutines:    runtime.NumGoroutine(),
		SSEClients:    sseClients,
		CameraStreams: cameraStreams,
		Serial:        serial,
	}

	if v, ok := readCPUTemp(c.thermalPath); ok {
		snap.CPUTempC = &v
		snap.CPUTempAvailable = true
	}
	if v, ok := readLoad1m(c.loadavgPath); ok {
		snap.Load1m = &v
		snap.LoadAvailable = true
	}
	if v, ok := readHostUptime(c.uptimePath); ok {
		snap.HostUptimeSeconds = &v
		snap.HostUptimeAvail = true
	}
	if totalMB, usedMB, pct, ok := readMemInfo(c.meminfoPath); ok {
		snap.MemTotalMB = &totalMB
		snap.MemUsedMB = &usedMB
		snap.MemUsedPct = &pct
		snap.MemAvailable = true
	}
	diskPath := c.dataDir
	if diskPath == "" {
		diskPath = "."
	}
	if totalGB, usedGB, pct, ok := readDiskUsage(diskPath); ok {
		snap.DiskTotalGB = &totalGB
		snap.DiskUsedGB = &usedGB
		snap.DiskUsedPct = &pct
		snap.DiskAvailable = true
	}
	return snap
}

func readCPUTemp(path string) (float64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	raw, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	if err != nil || math.IsNaN(raw) || math.IsInf(raw, 0) {
		return 0, false
	}
	// Linux thermal_zone0 reports millidegrees Celsius (e.g. 48200 -> 48.2°C).
	if raw > 200 {
		raw /= 1000.0
	}
	return round1(raw), true
}

func readLoad1m(path string) (float64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(b))
	if len(fields) < 1 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return round2(v), true
}

func readHostUptime(path string) (int64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(b))
	if len(fields) < 1 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return int64(v), true
}

func readMemInfo(path string) (totalMB, usedMB, usedPct float64, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, 0, false
	}
	var totalKB, availKB uint64
	var hasTotal, hasAvail bool
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				totalKB, hasTotal = v, true
			}
		case "MemAvailable:":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				availKB, hasAvail = v, true
			}
		}
	}
	if !hasTotal || !hasAvail || totalKB == 0 {
		return 0, 0, 0, false
	}
	var usedKB uint64
	if totalKB > availKB {
		usedKB = totalKB - availKB
	}
	totalMB = round1(float64(totalKB) / 1024.0)
	usedMB = round1(float64(usedKB) / 1024.0)
	usedPct = round1(float64(usedKB) * 100.0 / float64(totalKB))
	return totalMB, usedMB, usedPct, true
}

func readDiskUsage(path string) (totalGB, usedGB, usedPct float64, ok bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil || st.Blocks == 0 || st.Bsize <= 0 {
		return 0, 0, 0, false
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	avail := st.Bavail * bsize
	var used uint64
	if total > avail {
		used = total - avail
	}
	const gb = 1024.0 * 1024.0 * 1024.0
	totalGB = round2(float64(total) / gb)
	usedGB = round2(float64(used) / gb)
	usedPct = round1(float64(used) * 100.0 / float64(total))
	return totalGB, usedGB, usedPct, true
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
