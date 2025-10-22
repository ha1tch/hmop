//go:build freebsd
// +build freebsd

package main

/*
#include <sys/types.h>
#include <sys/sysctl.h>
#include <sys/user.h>
#include <kvm.h>
#include <limits.h>
#include <fcntl.h>
#include <stdlib.h>
*/
import "C"

import (
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

type FreeBSDCollector struct {
	cpuCount     int
	pageSize     int64
	lastCPUTimes map[int]ProcCPUTime
}

type ProcCPUTime struct {
	User   uint64
	System uint64
	Total  uint64
	When   time.Time
}

func newPlatformCollector() ProcessCollector {
	return &FreeBSDCollector{
		cpuCount:     runtime.NumCPU(),
		pageSize:     int64(syscall.Getpagesize()),
		lastCPUTimes: make(map[int]ProcCPUTime),
	}
}

func (c *FreeBSDCollector) GetProcesses() ([]Process, error) {
	processes := []Process{}

	// Get process list using sysctl
	mib := []int32{C.CTL_KERN, C.KERN_PROC, C.KERN_PROC_ALL, 0}
	
	// Get size first
	var size uintptr
	if err := sysctl(mib, nil, &size, nil, 0); err != nil {
		return nil, err
	}

	// Get processes
	buf := make([]byte, size)
	if err := sysctl(mib, &buf[0], &size, nil, 0); err != nil {
		return nil, err
	}

	// Parse kinfo_proc structures
	const procSize = int(unsafe.Sizeof(C.struct_kinfo_proc{}))
	count := int(size) / procSize

	for i := 0; i < count; i++ {
		offset := i * procSize
		if offset+procSize <= len(buf) {
			kproc := (*C.struct_kinfo_proc)(unsafe.Pointer(&buf[offset]))
			proc := c.convertKinfoProc(kproc)
			processes = append(processes, proc)
		}
	}

	return processes, nil
}

func (c *FreeBSDCollector) convertKinfoProc(kproc *C.struct_kinfo_proc) Process {
	proc := Process{
		PID:      int(kproc.ki_pid),
		PPID:     int(kproc.ki_ppid),
		UID:      int(kproc.ki_uid),
		Username: getUserName(int(kproc.ki_uid)),
		State:    c.parseState(kproc.ki_stat),
		Command:  C.GoString(&kproc.ki_comm[0]),
		VSZ:      uint64(kproc.ki_size) / 1024,     // Virtual size in KB
		RSS:      uint64(kproc.ki_rssize) * uint64(c.pageSize) / 1024, // RSS in KB
		Nice:     int(kproc.ki_nice),               // Nice value
		Priority: int(kproc.ki_pri.pri_level),      // Priority level
		Threads:  int(kproc.ki_numthreads),         // Number of threads
		// CPU time: user time + system time
		CPUTime:  time.Duration(kproc.ki_runtime) * time.Microsecond, // ki_runtime is in microseconds
	}

	// Calculate CPU usage
	c.updateCPUUsage(&proc, kproc)

	// Calculate memory percentage
	if totalMem := c.getTotalMemory(); totalMem > 0 {
		proc.Memory = float64(proc.RSS) / float64(totalMem) * 100.0
	}

	// Get full command line if available
	c.updateCommandLine(&proc)

	return proc
}

func (c *FreeBSDCollector) parseState(stat uint8) string {
	switch stat {
	case C.SRUN:
		return "R"
	case C.SIDL:
		return "I"
	case C.SSLEEP:
		return "S"
	case C.SSTOP:
		return "T"
	case C.SZOMB:
		return "Z"
	case C.SWAIT:
		return "W"
	case C.SLOCK:
		return "L"
	default:
		return "?"
	}
}

func (c *FreeBSDCollector) updateCPUUsage(proc *Process, kproc *C.struct_kinfo_proc) {
	// Calculate CPU time in ticks
	userTime := uint64(kproc.ki_rusage.ru_utime.tv_sec)*100 + uint64(kproc.ki_rusage.ru_utime.tv_usec)/10000
	sysTime := uint64(kproc.ki_rusage.ru_stime.tv_sec)*100 + uint64(kproc.ki_rusage.ru_stime.tv_usec)/10000
	totalTime := userTime + sysTime

	now := time.Now()
	
	if lastTime, ok := c.lastCPUTimes[proc.PID]; ok {
		timeDelta := now.Sub(lastTime.When).Seconds()
		if timeDelta > 0 {
			tickDelta := float64(totalTime - lastTime.Total)
			proc.CPU = (tickDelta / 100.0 / timeDelta) * 100.0
		}
	}

	c.lastCPUTimes[proc.PID] = ProcCPUTime{
		User:   userTime,
		System: sysTime,
		Total:  totalTime,
		When:   now,
	}
}

func (c *FreeBSDCollector) updateCommandLine(proc *Process) {
	// Try to get full command line using procstat
	cmd := exec.Command("procstat", "-c", strconv.Itoa(proc.PID))
	if output, err := cmd.Output(); err == nil {
		lines := strings.Split(string(output), "\n")
		if len(lines) > 1 {
			// Skip header, parse command
			fields := strings.Fields(lines[1])
			if len(fields) > 2 {
				proc.Command = strings.Join(fields[2:], " ")
			}
		}
	}
}

func (c *FreeBSDCollector) GetSystemInfo() (SystemInfo, error) {
	info := SystemInfo{
		CPUCores:     c.cpuCount,
		CPUCoreUsage: make([]float64, c.cpuCount),
	}

	// Get load average
	var loadavg [3]float64
	if err := syscall.Getloadavg(&loadavg, 3); err == nil {
		info.LoadAvg = loadavg
	}

	// Get memory info
	info.MemoryTotal = c.getTotalMemory()
	info.MemoryFree = c.getFreeMemory()
	info.MemoryUsed = info.MemoryTotal - info.MemoryFree
	
	// Get buffers and cache
	info.MemoryBuffer = c.getBufferMemory()
	info.MemoryCache = c.getCacheMemory()

	// Get swap info
	swapInfo := c.getSwapInfo()
	info.SwapTotal = swapInfo.Total
	info.SwapUsed = swapInfo.Used

	// Get CPU usage (simplified)
	info.CPUUsage = c.getCPUUsage()

	// Get uptime
	info.Uptime = c.getUptime()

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

	return info, nil
}

func (c *FreeBSDCollector) getTotalMemory() uint64 {
	mib := []int32{C.CTL_HW, C.HW_PHYSMEM}
	var physmem int64
	size := uintptr(8)
	
	if err := sysctl(mib, unsafe.Pointer(&physmem), &size, nil, 0); err == nil {
		return uint64(physmem) / 1024 // Convert to KB
	}
	
	return 0
}

func (c *FreeBSDCollector) getFreeMemory() uint64 {
	// Use sysctl to get VM stats
	cmd := exec.Command("sysctl", "-n", "vm.stats.vm.v_free_count")
	if output, err := cmd.Output(); err == nil {
		if pages, err := strconv.ParseUint(strings.TrimSpace(string(output)), 10, 64); err == nil {
			return pages * uint64(c.pageSize) / 1024
		}
	}
	return 0
}

func (c *FreeBSDCollector) getBufferMemory() uint64 {
	cmd := exec.Command("sysctl", "-n", "vfs.bufspace")
	if output, err := cmd.Output(); err == nil {
		if bufspace, err := strconv.ParseUint(strings.TrimSpace(string(output)), 10, 64); err == nil {
			return bufspace / 1024
		}
	}
	return 0
}

func (c *FreeBSDCollector) getCacheMemory() uint64 {
	cmd := exec.Command("sysctl", "-n", "vm.stats.vm.v_cache_count")
	if output, err := cmd.Output(); err == nil {
		if pages, err := strconv.ParseUint(strings.TrimSpace(string(output)), 10, 64); err == nil {
			return pages * uint64(c.pageSize) / 1024
		}
	}
	return 0
}

type SwapInfo struct {
	Total uint64
	Used  uint64
}

func (c *FreeBSDCollector) getSwapInfo() SwapInfo {
	info := SwapInfo{}
	
	// Use swapinfo command
	cmd := exec.Command("swapinfo", "-k")
	if output, err := cmd.Output(); err == nil {
		lines := strings.Split(string(output), "\n")
		for _, line := range lines {
			if strings.HasPrefix(line, "Total") {
				fields := strings.Fields(line)
				if len(fields) >= 3 {
					info.Total, _ = strconv.ParseUint(fields[1], 10, 64)
					info.Used, _ = strconv.ParseUint(fields[2], 10, 64)
				}
				break
			}
		}
	}
	
	return info
}

func (c *FreeBSDCollector) getCPUUsage() float64 {
	// Simplified: use load average
	var loadavg [3]float64
	if err := syscall.Getloadavg(&loadavg, 3); err == nil {
		usage := (loadavg[0] / float64(c.cpuCount)) * 100.0
		if usage > 100.0 {
			usage = 100.0
		}
		return usage
	}
	return 0.0
}

func (c *FreeBSDCollector) getUptime() time.Duration {
	// Get boot time using sysctl
	mib := []int32{C.CTL_KERN, C.KERN_BOOTTIME}
	var boottime syscall.Timeval
	size := uintptr(unsafe.Sizeof(boottime))
	
	if err := sysctl(mib, unsafe.Pointer(&boottime), &size, nil, 0); err == nil {
		bootTime := time.Unix(boottime.Sec, boottime.Usec*1000)
		return time.Since(bootTime)
	}
	
	return 0
}

// FreeBSD sysctl wrapper
func sysctl(mib []int32, old unsafe.Pointer, oldlen *uintptr, new unsafe.Pointer, newlen uintptr) error {
	_, _, errno := syscall.Syscall6(
		syscall.SYS___SYSCTL,
		uintptr(unsafe.Pointer(&mib[0])),
		uintptr(len(mib)),
		uintptr(old),
		uintptr(unsafe.Pointer(oldlen)),
		uintptr(new),
		newlen,
	)
	if errno != 0 {
		return errno
	}
	return nil
}
