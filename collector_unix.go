//go:build !linux && !darwin && !freebsd
// +build !linux,!darwin,!freebsd

package main

import (
	"bufio"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// FallbackCollector uses ps and other common Unix commands
type FallbackCollector struct {
	cpuCount     int
	lastCPUTimes map[int]float64
}

func newPlatformCollector() ProcessCollector {
	return &FallbackCollector{
		cpuCount:     runtime.NumCPU(),
		lastCPUTimes: make(map[int]float64),
	}
}

func (c *FallbackCollector) GetProcesses() ([]Process, error) {
	processes := []Process{}

	// Use ps with a format that should work on most Unix systems
	// BSD ps syntax is more portable than SysV
	cmd := exec.Command("ps", "aux")
	output, err := cmd.Output()
	if err != nil {
		// Try SysV style if BSD style fails
		cmd = exec.Command("ps", "-ef")
		output, err = cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("failed to execute ps: %v", err)
		}
		return c.parseSysVPs(output)
	}

	return c.parseBSDPs(output)
}

func (c *FallbackCollector) parseBSDPs(output []byte) ([]Process, error) {
	processes := []Process{}
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	
	// Skip header
	if scanner.Scan() {
		header := scanner.Text()
		// Verify it looks like ps aux output
		if !strings.Contains(header, "PID") {
			return nil, fmt.Errorf("unexpected ps output format")
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		
		if len(fields) < 11 {
			continue
		}

		proc := Process{}
		
		// Parse fields: USER PID %CPU %MEM VSZ RSS TT STAT STARTED TIME COMMAND
		proc.Username = fields[0]
		proc.PID, _ = strconv.Atoi(fields[1])
		proc.CPU, _ = strconv.ParseFloat(fields[2], 64)
		proc.Memory, _ = strconv.ParseFloat(fields[3], 64)
		proc.VSZ, _ = strconv.ParseUint(fields[4], 10, 64)
		proc.RSS, _ = strconv.ParseUint(fields[5], 10, 64)
		proc.State = c.parseState(fields[7])
		proc.Command = strings.Join(fields[10:], " ")

		// Get UID from username
		if uid, err := getUserID(proc.Username); err == nil {
			proc.UID = uid
		}

		processes = append(processes, proc)
	}

	return processes, nil
}

func (c *FallbackCollector) parseSysVPs(output []byte) ([]Process, error) {
	processes := []Process{}
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	
	// Skip header
	if scanner.Scan() {
		// Header varies by system
	}

	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		
		if len(fields) < 8 {
			continue
		}

		proc := Process{}
		
		// Parse fields: UID PID PPID C STIME TTY TIME CMD
		proc.Username = fields[0]
		proc.PID, _ = strconv.Atoi(fields[1])
		proc.PPID, _ = strconv.Atoi(fields[2])
		proc.Command = strings.Join(fields[7:], " ")

		// Get additional info using ps -p
		c.getProcessDetails(&proc)

		processes = append(processes, proc)
	}

	return processes, nil
}

func (c *FallbackCollector) getProcessDetails(proc *Process) {
	// Get detailed info for a specific process
	cmd := exec.Command("ps", "-p", strconv.Itoa(proc.PID), "-o", "user,pid,%cpu,%mem,vsz,rss,state,comm")
	output, err := cmd.Output()
	if err != nil {
		return
	}

	lines := strings.Split(string(output), "\n")
	if len(lines) < 2 {
		return
	}

	// Parse second line (first is header)
	fields := strings.Fields(lines[1])
	if len(fields) >= 8 {
		proc.Username = fields[0]
		proc.CPU, _ = strconv.ParseFloat(fields[2], 64)
		proc.Memory, _ = strconv.ParseFloat(fields[3], 64)
		proc.VSZ, _ = strconv.ParseUint(fields[4], 10, 64)
		proc.RSS, _ = strconv.ParseUint(fields[5], 10, 64)
		proc.State = fields[6]
		if proc.Command == "" {
			proc.Command = strings.Join(fields[7:], " ")
		}
	}
}

func (c *FallbackCollector) parseState(state string) string {
	// Common state mappings
	if len(state) > 0 {
		switch state[0] {
		case 'R':
			return "R" // Running
		case 'S', 'I':
			return "S" // Sleeping
		case 'T':
			return "T" // Stopped
		case 'Z':
			return "Z" // Zombie
		case 'D':
			return "D" // Disk wait
		default:
			return string(state[0])
		}
	}
	return "?"
}

func (c *FallbackCollector) GetSystemInfo() (SystemInfo, error) {
	info := SystemInfo{
		CPUCores:     c.cpuCount,
		CPUCoreUsage: make([]float64, c.cpuCount),
	}

	// Get load average - try multiple methods
	if err := c.getLoadAverage(&info.LoadAvg); err != nil {
		// Fallback: parse uptime command
		c.getLoadAverageFromUptime(&info.LoadAvg)
	}

	// Get memory info
	c.getMemoryInfo(&info)

	// Get CPU usage from load average
	if info.LoadAvg[0] > 0 {
		info.CPUUsage = (info.LoadAvg[0] / float64(c.cpuCount)) * 100.0
		if info.CPUUsage > 100.0 {
			info.CPUUsage = 100.0
		}
	}

	// Get uptime
	info.Uptime = c.getUptime()

	return info, nil
}

func (c *FallbackCollector) getLoadAverage(loadavg *[3]float64) error {
	// Try using getloadavg syscall if available
	var avg [3]float64
	err := syscall.Getloadavg(&avg, 3)
	if err == nil {
		*loadavg = avg
		return nil
	}
	return err
}

func (c *FallbackCollector) getLoadAverageFromUptime(loadavg *[3]float64) {
	cmd := exec.Command("uptime")
	output, err := cmd.Output()
	if err != nil {
		return
	}

	// Parse uptime output for load average
	str := string(output)
	if idx := strings.LastIndex(str, "load average:"); idx >= 0 {
		loads := strings.TrimSpace(str[idx+13:])
		parts := strings.Split(loads, ",")
		if len(parts) >= 3 {
			loadavg[0], _ = strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
			loadavg[1], _ = strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
			loadavg[2], _ = strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
		}
	}
}

func (c *FallbackCollector) getMemoryInfo(info *SystemInfo) {
	// Try various methods to get memory info
	
	// Method 1: Try free command (available on many systems)
	if c.getMemoryFromFree(info) {
		return
	}

	// Method 2: Try vmstat
	if c.getMemoryFromVMStat(info) {
		return
	}

	// Method 3: Try top in batch mode
	c.getMemoryFromTop(info)
}

func (c *FallbackCollector) getMemoryFromFree(info *SystemInfo) bool {
	cmd := exec.Command("free", "-k")
	output, err := cmd.Output()
	if err != nil {
		return false
	}

	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "Mem:") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				info.MemoryTotal, _ = strconv.ParseUint(fields[1], 10, 64)
				info.MemoryUsed, _ = strconv.ParseUint(fields[2], 10, 64)
				if len(fields) >= 4 {
					info.MemoryFree, _ = strconv.ParseUint(fields[3], 10, 64)
				}
			}
		} else if strings.HasPrefix(line, "Swap:") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				info.SwapTotal, _ = strconv.ParseUint(fields[1], 10, 64)
				info.SwapUsed, _ = strconv.ParseUint(fields[2], 10, 64)
			}
		}
	}

	return info.MemoryTotal > 0
}

func (c *FallbackCollector) getMemoryFromVMStat(info *SystemInfo) bool {
	cmd := exec.Command("vmstat", "-s", "-k")
	output, err := cmd.Output()
	if err != nil {
		return false
	}

	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			value, _ := strconv.ParseUint(fields[0], 10, 64)
			
			if strings.Contains(line, "total memory") {
				info.MemoryTotal = value
			} else if strings.Contains(line, "free memory") {
				info.MemoryFree = value
			} else if strings.Contains(line, "buffer memory") {
				info.MemoryBuffer = value
			} else if strings.Contains(line, "swap cache") || strings.Contains(line, "cache memory") {
				info.MemoryCache = value
			}
		}
	}

	if info.MemoryTotal > 0 && info.MemoryFree > 0 {
		info.MemoryUsed = info.MemoryTotal - info.MemoryFree - info.MemoryBuffer - info.MemoryCache
		return true
	}
	return false
}

func (c *FallbackCollector) getMemoryFromTop(info *SystemInfo) bool {
	cmd := exec.Command("top", "-b", "-n", "1")
	output, err := cmd.Output()
	if err != nil {
		return false
	}

	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()
		
		// Look for memory line (varies by system)
		if strings.Contains(line, "Mem:") || strings.Contains(line, "Memory:") {
			// Parse memory values - format varies significantly
			fields := strings.Fields(line)
			for i, field := range fields {
				if strings.HasSuffix(field, "total") && i > 0 {
					info.MemoryTotal = parseMemoryValue(fields[i-1])
				} else if strings.HasSuffix(field, "free") && i > 0 {
					info.MemoryFree = parseMemoryValue(fields[i-1])
				} else if strings.HasSuffix(field, "used") && i > 0 {
					info.MemoryUsed = parseMemoryValue(fields[i-1])
				}
			}
		}
	}

	return info.MemoryTotal > 0
}

func (c *FallbackCollector) getUptime() time.Duration {
	cmd := exec.Command("uptime", "-s")
	output, err := cmd.Output()
	if err == nil {
		// Some systems support uptime -s for boot time
		bootTimeStr := strings.TrimSpace(string(output))
		if bootTime, err := time.Parse("2006-01-02 15:04:05", bootTimeStr); err == nil {
			return time.Since(bootTime)
		}
	}

	// Fallback: parse regular uptime output
	cmd = exec.Command("uptime")
	output, err = cmd.Output()
	if err != nil {
		return 0
	}

	str := string(output)
	// Look for patterns like "up 2 days, 3:45" or "up 3:45"
	if idx := strings.Index(str, "up "); idx >= 0 {
		uptimeStr := str[idx+3:]
		if endIdx := strings.Index(uptimeStr, ","); endIdx > 0 {
			uptimeStr = uptimeStr[:endIdx]
		}
		
		// Parse various formats
		if strings.Contains(uptimeStr, "day") {
			// Format: "2 days"
			parts := strings.Fields(uptimeStr)
			if len(parts) >= 2 {
				days, _ := strconv.Atoi(parts[0])
				return time.Duration(days) * 24 * time.Hour
			}
		} else if strings.Contains(uptimeStr, ":") {
			// Format: "3:45" (hours:minutes)
			parts := strings.Split(uptimeStr, ":")
			if len(parts) >= 2 {
				hours, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
				minutes, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
				return time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute
			}
		}
	}

	return 0
}

// Helper functions
func parseMemoryValue(s string) uint64 {
	// Remove any suffix (K, M, G) and convert to KB
	s = strings.TrimSpace(s)
	multiplier := uint64(1)
	
	if strings.HasSuffix(s, "G") {
		multiplier = 1024 * 1024
		s = s[:len(s)-1]
	} else if strings.HasSuffix(s, "M") {
		multiplier = 1024
		s = s[:len(s)-1]
	} else if strings.HasSuffix(s, "K") {
		s = s[:len(s)-1]
	}

	value, _ := strconv.ParseUint(s, 10, 64)
	return value * multiplier
}

func getUserID(username string) (int, error) {
	cmd := exec.Command("id", "-u", username)
	output, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	
	uid, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil {
		return 0, err
	}
	
	return uid, nil
}
