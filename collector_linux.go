//go:build linux
// +build linux

package main

import (
	"bufio"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type LinuxCollector struct {
	pageSize      int64
	cpuCount      int
	lastCPUStats  CPUStats
	lastCoreStats []CPUStats // Per-core stats
	lastProcStats map[int]ProcStat
}

type CPUStats struct {
	User    uint64
	Nice    uint64
	System  uint64
	Idle    uint64
	IOWait  uint64
	IRQ     uint64
	SoftIRQ uint64
	Steal   uint64
	Total   uint64
	When    time.Time
}

type ProcStat struct {
	Utime  uint64
	Stime  uint64
	Total  uint64
	When   time.Time
}

func newPlatformCollector() ProcessCollector {
	cpuCount := getCPUCount()
	return &LinuxCollector{
		pageSize:      int64(os.Getpagesize()),
		cpuCount:      cpuCount,
		lastCoreStats: make([]CPUStats, cpuCount),
		lastProcStats: make(map[int]ProcStat),
	}
}

func getCPUCount() int {
	data, err := ioutil.ReadFile("/proc/cpuinfo")
	if err != nil {
		return 1
	}
	return strings.Count(string(data), "processor")
}

func getClockTicks() int64 {
	// Get the number of clock ticks per second
	// This is typically 100 on most systems but can vary
	ticks := int64(100) // Default fallback
	
	// Try to get the actual value using sysconf
	if sc, err := syscall.Sysconf(syscall.SC_CLK_TCK); err == nil && sc > 0 {
		ticks = sc
	}
	
	return ticks
}

func (c *LinuxCollector) GetProcesses() ([]Process, error) {
	processes := []Process{}

	// Read all PIDs from /proc
	entries, err := ioutil.ReadDir("/proc")
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		// Skip non-numeric directories
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		proc, err := c.readProcess(pid)
		if err != nil {
			continue // Process might have exited
		}
		processes = append(processes, proc)
	}

	return processes, nil
}

func (c *LinuxCollector) readProcess(pid int) (Process, error) {
	proc := Process{PID: pid}

	// Read /proc/[pid]/stat
	statPath := fmt.Sprintf("/proc/%d/stat", pid)
	statData, err := ioutil.ReadFile(statPath)
	if err != nil {
		return proc, err
	}

	// Parse stat file
	// Format: pid (comm) state ppid pgrp session tty_nr tpgid flags minflt cminflt majflt cmajflt utime stime ...
	statStr := string(statData)
	
	// Find the last ) to handle process names with spaces or parentheses
	endParen := strings.LastIndex(statStr, ")")
	if endParen == -1 {
		return proc, fmt.Errorf("invalid stat format")
	}

	// Extract command name
	startParen := strings.Index(statStr, "(")
	if startParen != -1 && endParen > startParen {
		proc.Command = statStr[startParen+1:endParen]
	}

	// Parse fields after )
	fields := strings.Fields(statStr[endParen+1:])
	if len(fields) < 20 {
		return proc, fmt.Errorf("insufficient stat fields")
	}

	// State is the first field after )
	proc.State = fields[0]

	// Parse numeric fields
	proc.PPID, _ = strconv.Atoi(fields[1])
	
	// CPU times (utime, stime, cutime, cstime) are fields 11-14 (0-indexed)
	utime, _ := strconv.ParseUint(fields[11], 10, 64)
	stime, _ := strconv.ParseUint(fields[12], 10, 64)
	cutime, _ := strconv.ParseUint(fields[13], 10, 64)
	cstime, _ := strconv.ParseUint(fields[14], 10, 64)
	
	// Calculate total CPU time in ticks
	totalTicks := utime + stime + cutime + cstime
	
	// Convert ticks to duration
	clockTicks := getClockTicks()
	proc.CPUTime = time.Duration(totalTicks) * time.Second / time.Duration(clockTicks)
	
	// Priority (field 17, 0-indexed) - kernel adds 100 to the actual priority
	if len(fields) > 17 {
		pri, _ := strconv.Atoi(fields[17])
		proc.Priority = pri - 100
	}
	
	// Nice value (field 18, 0-indexed)
	if len(fields) > 18 {
		proc.Nice, _ = strconv.Atoi(fields[18])
	}
	
	// Number of threads (field 19, 0-indexed)
	if len(fields) > 19 {
		proc.Threads, _ = strconv.Atoi(fields[19])
	}
	
	// Store current CPU stats for next calculation
	procStat := ProcStat{
		Utime: utime,
		Stime: stime,
		Total: totalTicks,
		When:  time.Now(),
	}
	
	// Calculate CPU usage if we have previous stats
	if lastStat, ok := c.lastProcStats[pid]; ok {
		timeDelta := procStat.When.Sub(lastStat.When).Seconds()
		if timeDelta > 0 {
			clockTicks := float64(getClockTicks())
			cpuDelta := float64(procStat.Total - lastStat.Total)
			proc.CPU = (cpuDelta / clockTicks / timeDelta) * 100.0
		}
	}
	c.lastProcStats[pid] = procStat

	// Virtual memory size (field 20, 0-indexed)
	if len(fields) > 20 {
		vsize, _ := strconv.ParseUint(fields[20], 10, 64)
		proc.VSZ = vsize / 1024 // Convert to KB
	}

	// RSS (field 21, 0-indexed) in pages
	if len(fields) > 21 {
		rss, _ := strconv.ParseInt(fields[21], 10, 64)
		proc.RSS = uint64(rss * c.pageSize / 1024) // Convert to KB
	}

	// Read /proc/[pid]/status for additional info
	statusPath := fmt.Sprintf("/proc/%d/status", pid)
	if statusData, err := ioutil.ReadFile(statusPath); err == nil {
		scanner := bufio.NewScanner(strings.NewReader(string(statusData)))
		for scanner.Scan() {
			line := scanner.Text()
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				switch parts[0] {
				case "Uid:":
					proc.UID, _ = strconv.Atoi(parts[1])
					proc.Username = getUserName(proc.UID)
				case "VmRSS:":
					// More accurate RSS from status file
					if len(parts) >= 2 {
						rss, _ := strconv.ParseUint(parts[1], 10, 64)
						proc.RSS = rss
					}
				}
			}
		}
	}

	// Get memory percentage
	memInfo := c.readMemInfo()
	if memInfo.MemTotal > 0 {
		proc.Memory = float64(proc.RSS) / float64(memInfo.MemTotal) * 100.0
	}

	// Read cmdline for full command
	cmdlinePath := fmt.Sprintf("/proc/%d/cmdline", pid)
	if cmdlineData, err := ioutil.ReadFile(cmdlinePath); err == nil {
		// Replace null bytes with spaces
		cmdline := strings.Replace(string(cmdlineData), "\x00", " ", -1)
		cmdline = strings.TrimSpace(cmdline)
		if cmdline != "" {
			proc.Command = cmdline
			// Truncate if too long
			if len(proc.Command) > 80 {
				proc.Command = proc.Command[:77] + "..."
			}
		}
	}

	return proc, nil
}

func (c *LinuxCollector) GetSystemInfo() (SystemInfo, error) {
	info := SystemInfo{
		CPUCores:     c.cpuCount,
		CPUCoreUsage: make([]float64, c.cpuCount),
	}

	// Get process statistics for task counts
	processes, err := c.GetProcesses()
	if err == nil {
		info.TotalTasks = len(processes)
		info.TotalThreads = 0
		info.RunningTasks = 0
		
		for _, proc := range processes {
			info.TotalThreads += proc.Threads
			if proc.State == "R" {
				info.RunningTasks++
			}
		}
	}

	// Get overall and per-core CPU usage
	cpuStats, coreStats := c.readAllCPUStats()
	
	// Calculate overall CPU usage
	if !c.lastCPUStats.When.IsZero() {
		total := cpuStats.Total - c.lastCPUStats.Total
		idle := cpuStats.Idle - c.lastCPUStats.Idle
		if total > 0 {
			info.CPUUsage = float64(total-idle) / float64(total) * 100.0
		}
	}
	c.lastCPUStats = cpuStats
	
	// Calculate per-core CPU usage
	for i := 0; i < c.cpuCount && i < len(coreStats); i++ {
		// Ensure lastCoreStats has enough elements
		if i >= len(c.lastCoreStats) {
			c.lastCoreStats = append(c.lastCoreStats, CPUStats{})
		}
		
		if !c.lastCoreStats[i].When.IsZero() {
			total := coreStats[i].Total - c.lastCoreStats[i].Total
			idle := coreStats[i].Idle - c.lastCoreStats[i].Idle
			if total > 0 {
				info.CPUCoreUsage[i] = float64(total-idle) / float64(total) * 100.0
			}
		}
		c.lastCoreStats[i] = coreStats[i]
	}

	// Get load average
	if loadavgData, err := ioutil.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(loadavgData))
		if len(fields) >= 3 {
			info.LoadAvg[0], _ = strconv.ParseFloat(fields[0], 64)
			info.LoadAvg[1], _ = strconv.ParseFloat(fields[1], 64)
			info.LoadAvg[2], _ = strconv.ParseFloat(fields[2], 64)
		}
	}

	// Get memory info
	memInfo := c.readMemInfo()
	info.MemoryTotal = memInfo.MemTotal
	info.MemoryFree = memInfo.MemFree
	info.MemoryBuffer = memInfo.Buffers
	info.MemoryCache = memInfo.Cached
	info.MemoryUsed = info.MemoryTotal - info.MemoryFree - info.MemoryBuffer - info.MemoryCache
	info.SwapTotal = memInfo.SwapTotal
	info.SwapUsed = memInfo.SwapTotal - memInfo.SwapFree

	// Get uptime
	if uptimeData, err := ioutil.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(uptimeData))
		if len(fields) >= 1 {
			seconds, _ := strconv.ParseFloat(fields[0], 64)
			info.Uptime = time.Duration(seconds) * time.Second
		}
	}

	return info, nil
}

func (c *LinuxCollector) readCPUStats() CPUStats {
	stats := CPUStats{When: time.Now()}

	data, err := ioutil.ReadFile("/proc/stat")
	if err != nil {
		return stats
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "cpu ") {
			fields := strings.Fields(line)
			if len(fields) >= 8 {
				stats.User, _ = strconv.ParseUint(fields[1], 10, 64)
				stats.Nice, _ = strconv.ParseUint(fields[2], 10, 64)
				stats.System, _ = strconv.ParseUint(fields[3], 10, 64)
				stats.Idle, _ = strconv.ParseUint(fields[4], 10, 64)
				stats.IOWait, _ = strconv.ParseUint(fields[5], 10, 64)
				stats.IRQ, _ = strconv.ParseUint(fields[6], 10, 64)
				stats.SoftIRQ, _ = strconv.ParseUint(fields[7], 10, 64)
				if len(fields) >= 9 {
					stats.Steal, _ = strconv.ParseUint(fields[8], 10, 64)
				}
				stats.Total = stats.User + stats.Nice + stats.System + stats.Idle + 
					stats.IOWait + stats.IRQ + stats.SoftIRQ + stats.Steal
			}
			break
		}
	}

	return stats
}

func (c *LinuxCollector) readAllCPUStats() (CPUStats, []CPUStats) {
	overall := CPUStats{When: time.Now()}
	cores := make([]CPUStats, c.cpuCount)

	data, err := ioutil.ReadFile("/proc/stat")
	if err != nil {
		return overall, cores
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	coreIdx := 0
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}

		var stats *CPUStats
		if strings.HasPrefix(line, "cpu ") {
			stats = &overall
		} else if strings.HasPrefix(line, "cpu") && coreIdx < c.cpuCount {
			// Parse cpu0, cpu1, etc.
			stats = &cores[coreIdx]
			coreIdx++
		} else {
			continue
		}

		stats.When = time.Now()
		stats.User, _ = strconv.ParseUint(fields[1], 10, 64)
		stats.Nice, _ = strconv.ParseUint(fields[2], 10, 64)
		stats.System, _ = strconv.ParseUint(fields[3], 10, 64)
		stats.Idle, _ = strconv.ParseUint(fields[4], 10, 64)
		stats.IOWait, _ = strconv.ParseUint(fields[5], 10, 64)
		stats.IRQ, _ = strconv.ParseUint(fields[6], 10, 64)
		stats.SoftIRQ, _ = strconv.ParseUint(fields[7], 10, 64)
		if len(fields) >= 9 {
			stats.Steal, _ = strconv.ParseUint(fields[8], 10, 64)
		}
		stats.Total = stats.User + stats.Nice + stats.System + stats.Idle + 
			stats.IOWait + stats.IRQ + stats.SoftIRQ + stats.Steal
	}

	return overall, cores
}

type MemInfo struct {
	MemTotal  uint64
	MemFree   uint64
	Buffers   uint64
	Cached    uint64
	SwapTotal uint64
	SwapFree  uint64
}

func (c *LinuxCollector) readMemInfo() MemInfo {
	info := MemInfo{}

	data, err := ioutil.ReadFile("/proc/meminfo")
	if err != nil {
		return info
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			value, _ := strconv.ParseUint(fields[1], 10, 64)
			switch fields[0] {
			case "MemTotal:":
				info.MemTotal = value
			case "MemFree:":
				info.MemFree = value
			case "Buffers:":
				info.Buffers = value
			case "Cached:":
				info.Cached = value
			case "SwapTotal:":
				info.SwapTotal = value
			case "SwapFree:":
				info.SwapFree = value
			}
		}
	}

	return info
}
