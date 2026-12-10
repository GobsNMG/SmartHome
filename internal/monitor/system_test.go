package monitor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectorParsesProcAndThermalAndHandlesMissingThermal(t *testing.T) {
	dir := t.TempDir()
	thermal := filepath.Join(dir, "temp")
	meminfo := filepath.Join(dir, "meminfo")
	loadavg := filepath.Join(dir, "loadavg")
	uptime := filepath.Join(dir, "uptime")

	if err := os.WriteFile(thermal, []byte("48250\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meminfo, []byte("MemTotal:       4000000 kB\nMemFree:        1000000 kB\nMemAvailable:   3000000 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loadavg, []byte("0.42 0.31 0.25 1/120 456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uptime, []byte("86412.55 12345.00\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c := NewCollector("test", true, dir)
	c.thermalPath = thermal
	c.meminfoPath = meminfo
	c.loadavgPath = loadavg
	c.uptimePath = uptime

	s := c.Collect(2, 1, SerialStatus{Connected: true, Online: true, Port: "sim", SigMode: "fnv16", Seq: 99})
	if !s.CPUTempAvailable || s.CPUTempC == nil || *s.CPUTempC != 48.3 {
		t.Fatalf("cpu temp: avail=%v val=%v", s.CPUTempAvailable, s.CPUTempC)
	}
	if !s.MemAvailable || s.MemUsedPct == nil || *s.MemUsedPct != 25.0 {
		t.Fatalf("mem: avail=%v pct=%v", s.MemAvailable, s.MemUsedPct)
	}
	if !s.LoadAvailable || s.Load1m == nil || *s.Load1m != 0.42 {
		t.Fatalf("load: avail=%v val=%v", s.LoadAvailable, s.Load1m)
	}
	if !s.HostUptimeAvail || s.HostUptimeSeconds == nil || *s.HostUptimeSeconds != 86412 {
		t.Fatalf("uptime: avail=%v val=%v", s.HostUptimeAvail, s.HostUptimeSeconds)
	}
	if !s.DiskAvailable || s.DiskTotalGB == nil || *s.DiskTotalGB <= 0 {
		t.Fatalf("disk: avail=%v total=%v", s.DiskAvailable, s.DiskTotalGB)
	}
	if s.SSEClients != 2 || s.CameraStreams != 1 || s.Serial.Seq != 99 {
		t.Fatalf("status fields mismatch: %+v", s)
	}

	// Simulate WSL / host without thermal zone: must report unavailable, never invent a value.
	c.thermalPath = filepath.Join(dir, "missing-thermal")
	s2 := c.Collect(0, 0, SerialStatus{})
	if s2.CPUTempAvailable || s2.CPUTempC != nil {
		t.Fatalf("missing thermal zone must be unavailable/nil, got avail=%v val=%v", s2.CPUTempAvailable, s2.CPUTempC)
	}
}
