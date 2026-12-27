package sysinfo

// MemStats is a snapshot of the machine's memory (MB), disk, load and pressure.
type MemStats struct {
	TotalMB      float64 `json:"total_mb"`
	AvailableMB  float64 `json:"available_mb"` // usable without swapping: see availableMB (macOS), MemAvailable (Linux)
	CompressedMB float64 `json:"compressed_mb"`
	WiredMB      float64 `json:"wired_mb"`
	SwapTotalMB  float64 `json:"swap_total_mb"`
	SwapUsedMB   float64 `json:"swap_used_mb"`
	FreePercent  int     `json:"free_percent"` // available as a share of total
	DiskFreeGB   float64 `json:"disk_free_gb"` // on /
	Load1        float64 `json:"load1"`
	Cores        int     `json:"cores"`
	// PressureLevel is the kernel's own verdict: 1 normal, 2 warning, 4 critical.
	PressureLevel int `json:"pressure_level"`
	// Thermal is macOS's thermal pressure: 0 nominal, 1 moderate, 2 heavy (the Mac is slowing
	// itself down), 3 and 4 critical; -1 unknown (Linux, or unreadable). See ThermalLevel.
	Thermal  int     `json:"thermal"`
	Swapouts float64 `json:"-"` // cumulative, in MB
	// SwapUnread: vm_stat could not be read, so Swapouts is not a reading.
	SwapUnread bool `json:"-"`
}

// SelfUsage is what the daemon itself costs the machine.
type SelfUsage struct {
	RSSMB      float64 `json:"rss_mb"`      // peak resident memory
	HeapMB     float64 `json:"heap_mb"`     // live Go heap
	CPUPercent float64 `json:"cpu_percent"` // average over the last minute or so
	Goroutines int     `json:"goroutines"`
	SweepMS    float64 `json:"sweep_ms"` // duration of the last sweep
}
