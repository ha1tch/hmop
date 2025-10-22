//go:build darwin && !nocgo
// +build darwin,!nocgo

// Darwin (macOS) Process Collector - Safe CGO Version
//
// This implementation uses libproc with extensive safety checks to prevent crashes.
// It includes fallback mechanisms if CGO operations fail.

package main

/*
#cgo LDFLAGS: -framework CoreFoundation -framework IOKit
#include <libproc.h>
#include <sys/sysctl.h>
#include <sys/types.h>
#include <mach/mach_init.h>
#include <mach/mach_host.h>
#include <mach/host_info.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <pwd.h>

// Safe wrapper for process info
int safe_get_process_info(pid_t pid, struct proc_taskallinfo *pti) {
    if (pti == NULL) return -1;
    memset(pti, 0, sizeof(struct proc_taskallinfo));

    int ret = proc_pidinfo(pid, PROC_PIDTASKALLINFO, 0, pti, sizeof(struct proc_taskallinfo));
    if (ret == sizeof(struct proc_taskallinfo)) {
        return 0;
    }
    return -1;
}

// Safe wrapper for process path
int safe_get_process_path(pid_t pid, char *pathbuf, int bufsize) {
    if (pathbuf == NULL || bufsize <= 0) return -1;
    memset(pathbuf, 0, bufsize);
    return proc_pidpath(pid, pathbuf, bufsize);
}

// Safe wrapper for PID list
int safe_get_all_pids(pid_t *pids, int maxpids) {
    if (pids == NULL || maxpids <= 0) return 0;

    // First get count
    int bytes_needed = proc_listallpids(NULL, 0);
    if (bytes_needed <= 0) return 0;

    int count = bytes_needed / sizeof(pid_t);
    if (count > maxpids) count = maxpids;

    // Now get actual PIDs
    int bytes = proc_listallpids(pids, count * sizeof(pid_t));
    if (bytes <= 0) return 0;

    return bytes / sizeof(pid_t);
}

// For load average
double loadavg[3];
int get_loadavg() {
    return getloadavg(loadavg, 3);
}
*/
import "C"
import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	//	"syscall"
	"time"
	"unsafe"
)

type DarwinCollector struct {
	cpuCount      int
	pageSize      int64
	lastCPUTicks  []C.natural_t
	lastCheckTime time.Time
	lastProcStats map[int]ProcStat
}

type ProcStat struct {
	Utime uint64
	Stime uint64
	Total uint64
	When  time.Time
}

func newPlatformCollector() ProcessCollector {
	cpuCount := runtime.NumCPU()
	return &DarwinCollector{
		cpuCount:      cpuCount,
		pageSize:      int64(os.Getpagesize()),
		lastCPUTicks:  make([]C.natural_t, cpuCount*C.CPU_STATE_MAX),
		lastCheckTime: time.Now(),
		lastProcStats: make(map[int]ProcStat),
	}
}

func (c *DarwinCollector) GetProcesses() ([]Process, error) {
	// Try libproc first, fall back to ps if it fails
	processes, err := c.getProcessesUsingLibproc()
	if err != nil {
		// Fallback to ps command
		return c.getProcessesUsingPS()
	}
	return processes, nil
}

func (c *DarwinCollector) getProcessesUsingLibproc() ([]Process, error) {
	// Get list of all PIDs safely
	maxPids := 4096
	pids := make([]C.pid_t, maxPids)
	count := C.safe_get_all_pids(&pids[0], C.int(maxPids))

	if count <= 0 {
		return nil, fmt.Errorf("libproc failed to get process list")
	}

	processes := make([]Process, 0, count)

	for i := 0; i < int(count); i++ {
		pid := int(pids[i])
		if pid <= 0 {
			continue
		}

		proc, err := c.getProcessInfo(pid)
		if err != nil {
			continue
		}

		processes = append(processes, proc)
	}

	// Clean up old stats
	currentPIDs := make(map[int]bool)
	for _, p := range processes {
		currentPIDs[p.PID] = true
	}
	for pid := range c.lastProcStats {
		if !currentPIDs[pid] {
			delete(c.lastProcStats, pid)
		}
	}

	return processes, nil
}

func (c *DarwinCollector) getProcessInfo(pid int) (Process, error) {
	var pti C.struct_proc_taskallinfo

	if C.safe_get_process_info(C.pid_t(pid), &pti) != 0 {
		return Process{}, fmt.Errorf("failed to get process info")
	}

	// Safely extract command name
	cmdBytes := make([]byte, C.MAXCOMLEN+1)
	for i := 0; i < C.MAXCOMLEN; i++ {
		b := byte(pti.pbsd.pbi_comm[i])
		if b == 0 {
			break
		}
		cmdBytes[i] = b
	}
	cmdName := string(bytes.TrimRight(cmdBytes, "\x00"))

	proc := Process{
		PID:      pid,
		PPID:     int(pti.pbsd.pbi_ppid),
		UID:      int(pti.pbsd.pbi_uid),
		Nice:     int(pti.pbsd.pbi_nice),
		State:    translateState(uint32(pti.pbsd.pbi_status)),
		Command:  cmdName,
		Username: getUserName(int(pti.pbsd.pbi_uid)),
		VSZ:      uint64(pti.ptinfo.pti_virtual_size) / 1024,
		RSS:      uint64(pti.ptinfo.pti_resident_size) / 1024,
		Threads:  int(pti.ptinfo.pti_threadnum),
		Priority: int(pti.ptinfo.pti_priority),
		CPUTime:  time.Duration(pti.ptinfo.pti_total_user + pti.ptinfo.pti_total_system),
	}

	// CPU percentage calculation
	currentStat := ProcStat{
		Utime: uint64(pti.ptinfo.pti_total_user),
		Stime: uint64(pti.ptinfo.pti_total_system),
		Total: uint64(pti.ptinfo.pti_total_user + pti.ptinfo.pti_total_system),
		When:  time.Now(),
	}

	if lastStat, ok := c.lastProcStats[pid]; ok {
		timeDelta := currentStat.When.Sub(lastStat.When).Seconds()
		if timeDelta > 0 && currentStat.Total >= lastStat.Total {
			cpuDelta := float64(currentStat.Total - lastStat.Total)
			proc.CPU = (cpuDelta / 1e9 / timeDelta) * 100.0
			if proc.CPU > 100.0*float64(c.cpuCount) {
				proc.CPU = 100.0 * float64(c.cpuCount)
			}
		}
	}
	c.lastProcStats[pid] = currentStat

	// Memory percentage
	if totalMem := c.getTotalMemory(); totalMem > 0 {
		proc.Memory = float64(proc.RSS) / float64(totalMem) * 100.0
	}

	// Try to get full path
	pathBuf := make([]byte, 1024)
	pathLen := C.safe_get_process_path(C.pid_t(pid), (*C.char)(unsafe.Pointer(&pathBuf[0])), 1024)
	if pathLen > 0 && pathLen < 1024 {
		fullPath := string(pathBuf[:pathLen])
		if idx := strings.LastIndex(fullPath, "/"); idx >= 0 && idx < len(fullPath)-1 {
			proc.Command = fullPath[idx+1:]
		}
	}

	return proc, nil
}

func translateState(status uint32) string {
	const (
		SIDL   = 1
		SRUN   = 2
		SSLEEP = 3
		SSTOP  = 4
		SZOMB  = 5
	)

	switch status {
	case SIDL:
		return "I"
	case SRUN:
		return "R"
	case SSLEEP:
		return "S"
	case SSTOP:
		return "T"
	case SZOMB:
		return "Z"
	default:
		return "?"
	}
}

func (c *DarwinCollector) getProcessesUsingPS() ([]Process, error) {
	cmd := exec.Command("ps", "axo", "pid,ppid,uid,user,%cpu,%mem,vsz,rss,state,nice,pri,time,nlwp,comm")
	cmd.Stderr = nil
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	processes := []Process{}
	lines := strings.Split(string(output), "\n")
	if len(lines) < 2 {
		return nil, fmt.Errorf("no process data")
	}

	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) < 14 {
			continue
		}

		proc := Process{
			PID:      atoi(fields[0]),
			PPID:     atoi(fields[1]),
			UID:      atoi(fields[2]),
			Username: fields[3],
			CPU:      atof(fields[4]),
			Memory:   atof(fields[5]),
			VSZ:      atoui64(fields[6]),
			RSS:      atoui64(fields[7]),
			State:    fields[8],
			Nice:     atoi(fields[9]),
			Priority: atoi(fields[10]),
			CPUTime:  parsePSTime(fields[11]),
			Threads:  atoi(fields[12]),
			Command:  strings.Join(fields[13:], " "),
		}

		processes = append(processes, proc)
	}

	return processes, nil
}

func (c *DarwinCollector) GetSystemInfo() (SystemInfo, error) {
	info := SystemInfo{
		CPUCores:     c.cpuCount,
		CPUCoreUsage: make([]float64, c.cpuCount),
	}

	// Get load average
	if C.get_loadavg() != -1 {
		info.LoadAvg[0] = float64(C.loadavg[0])
		info.LoadAvg[1] = float64(C.loadavg[1])
		info.LoadAvg[2] = float64(C.loadavg[2])
	}

	// Get memory info
	info.MemoryTotal = c.getTotalMemory() / 1024
	info.MemoryFree = c.getFreeMemory() / 1024
	info.MemoryUsed = info.MemoryTotal - info.MemoryFree

	// Get swap info
	swapInfo := c.getSwapInfo()
	info.SwapTotal = swapInfo.Total / 1024
	info.SwapUsed = swapInfo.Used / 1024

	// Get CPU usage
	info.CPUUsage = c.getCPUUsage()

	// Get per-core usage (simplified)
	if info.CPUUsage > 0 {
		avgPerCore := info.CPUUsage / float64(c.cpuCount)
		for i := 0; i < c.cpuCount; i++ {
			info.CPUCoreUsage[i] = avgPerCore
		}
	}

	// Uptime
	info.Uptime = c.getUptime()

	// Process stats
	processes, _ := c.GetProcesses()
	info.TotalTasks = len(processes)
	for _, p := range processes {
		info.TotalThreads += p.Threads
		if p.State == "R" {
			info.RunningTasks++
		}
	}

	return info, nil
}

func (c *DarwinCollector) getCPUUsage() float64 {
	// Use top command as fallback
	cmd := exec.Command("top", "-l", "1", "-n", "0")
	output, err := cmd.Output()
	if err != nil {
		return 0.0
	}

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, "CPU usage:") {
			fields := strings.Fields(line)
			for i, field := range fields {
				if strings.HasSuffix(field, "%") && i > 0 && fields[i-1] == "idle" {
					idle, err := strconv.ParseFloat(strings.TrimSuffix(field, "%"), 64)
					if err == nil {
						return 100.0 - idle
					}
				}
			}
		}
	}
	return 0.0
}

func (c *DarwinCollector) getTotalMemory() uint64 {
	var memsize uint64
	size := unsafe.Sizeof(memsize)
	name := C.CString("hw.memsize")
	defer C.free(unsafe.Pointer(name))

	if C.sysctlbyname(name, unsafe.Pointer(&memsize), (*C.size_t)(unsafe.Pointer(&size)), nil, 0) == 0 {
		return memsize / 1024
	}
	return 0
}

func (c *DarwinCollector) getFreeMemory() uint64 {
	cmd := exec.Command("vm_stat")
	output, err := cmd.Output()
	if err != nil {
		return 0
	}

	var pagesFree, pagesInactive uint64
	lines := strings.Split(string(output), "\n")

	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		if strings.HasPrefix(line, "Pages free:") {
			pagesFree = atoui64(strings.TrimSuffix(fields[2], "."))
		} else if strings.HasPrefix(line, "Pages inactive:") {
			pagesInactive = atoui64(strings.TrimSuffix(fields[2], "."))
		}
	}

	return (pagesFree + pagesInactive) * uint64(c.pageSize) / 1024
}

func (c *DarwinCollector) getSwapInfo() struct{ Total, Used, Free uint64 } {
	cmd := exec.Command("sysctl", "-n", "vm.swapusage")
	output, err := cmd.Output()
	if err != nil {
		return struct{ Total, Used, Free uint64 }{}
	}

	var total, used float32
	fmt.Sscanf(string(output), "total = %fM  used = %fM", &total, &used)

	return struct{ Total, Used, Free uint64 }{
		Total: uint64(total * 1024 * 1024),
		Used:  uint64(used * 1024 * 1024),
		Free:  uint64((total - used) * 1024 * 1024),
	}
}

func (c *DarwinCollector) getUptime() time.Duration {
	cmd := exec.Command("sysctl", "-n", "kern.boottime")
	output, err := cmd.Output()
	if err != nil {
		return 0
	}

	var sec int64
	fmt.Sscanf(string(output), "{ sec = %d", &sec)

	if sec > 0 {
		return time.Since(time.Unix(sec, 0))
	}
	return 0
}

// Helper functions
func parsePSTime(s string) time.Duration {
	parts := strings.Split(s, ":")
	if len(parts) == 2 {
		minutes := atoi(parts[0])
		seconds := atof(parts[1])
		return time.Duration(minutes)*time.Minute + time.Duration(seconds*float64(time.Second))
	} else if len(parts) == 3 {
		hours := atoi(parts[0])
		minutes := atoi(parts[1])
		seconds := atoi(parts[2])
		return time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second
	}
	return 0
}

func atoi(s string) int {
	i, _ := strconv.Atoi(s)
	return i
}

func atof(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func atoui64(s string) uint64 {
	u, _ := strconv.ParseUint(s, 10, 64)
	return u
}
