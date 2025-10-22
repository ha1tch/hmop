package main

import (
	"fmt"
	"io/ioutil"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/gdamore/tcell/v2"
)

// Process represents a single process
type Process struct {
	PID      int
	PPID     int
	UID      int
	CPU      float64
	Memory   float64
	VSZ      uint64        // Virtual memory size in KB
	RSS      uint64        // Resident set size in KB
	State    string
	Command  string
	Username string
	Nice     int           // Nice value (-20 to 19)
	Priority int           // Kernel scheduling priority
	CPUTime  time.Duration // Total CPU time used
	Threads  int           // Number of threads
}

// SystemInfo represents system-wide statistics
type SystemInfo struct {
	CPUUsage     float64   // Overall CPU usage
	CPUCoreUsage []float64 // Per-core CPU usage
	CPUCores     int
	LoadAvg      [3]float64
	MemoryTotal  uint64 // in KB
	MemoryUsed   uint64 // in KB
	MemoryFree   uint64 // in KB
	MemoryBuffer uint64 // in KB
	MemoryCache  uint64 // in KB
	SwapTotal    uint64 // in KB
	SwapUsed     uint64 // in KB
	Uptime       time.Duration
	TotalTasks   int    // Total number of processes
	TotalThreads int    // Sum of all process threads
	RunningTasks int    // Processes in 'R' state
}

// ProcessCollector is the interface for platform-specific process collection
type ProcessCollector interface {
	GetProcesses() ([]Process, error)
	GetSystemInfo() (SystemInfo, error)
}

// App represents the main application
type App struct {
	screen      tcell.Screen
	collector   ProcessCollector
	processes   []Process
	systemInfo  SystemInfo
	selectedRow int
	scrollPos   int
	sortBy      string
	quit        chan bool
	redraw      chan bool
	lastCPUTimes map[int]CPUTime
}

// CPUTime stores CPU usage information for a process
type CPUTime struct {
	User   uint64
	System uint64
	Total  uint64
	When   time.Time
}

func main() {
	app := &App{
		quit:         make(chan bool),
		redraw:       make(chan bool, 1),
		sortBy:       "cpu",
		lastCPUTimes: make(map[int]CPUTime),
	}

	// Create platform-specific collector
	app.collector = NewProcessCollector()

	// Initialize screen
	screen, err := tcell.NewScreen()
	if err != nil {
		panic(err)
	}
	if err := screen.Init(); err != nil {
		panic(err)
	}
	defer screen.Fini()

	app.screen = screen
	screen.EnableMouse()
	screen.Clear()

	// Handle signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigChan
		close(app.quit)
	}()

	// Start data collection goroutine
	go app.collectData()
	
	// Force initial data collection and draw
	app.updateData()
	app.draw()

	// Main event loop
	app.run()
}

func (app *App) run() {
	// Draw initial screen
	app.draw()
	
	// Create event channel
	eventCh := make(chan tcell.Event, 1)
	
	// Start event polling goroutine
	go func() {
		for {
			ev := app.screen.PollEvent()
			select {
			case eventCh <- ev:
			case <-app.quit:
				return
			}
		}
	}()
	
	// Create a ticker for regular redraws (separate from data collection)
	drawTicker := time.NewTicker(250 * time.Millisecond)
	defer drawTicker.Stop()
	
	for {
		select {
		case <-app.quit:
			return
		case <-app.redraw:
			app.draw()
		case <-drawTicker.C:
			app.draw()
		case ev := <-eventCh:
			app.handleEvent(ev)
			app.draw()
		}
	}
}

func (app *App) handleEvent(ev tcell.Event) {
	switch ev := ev.(type) {
	case *tcell.EventKey:
		switch ev.Key() {
		case tcell.KeyEscape, tcell.KeyCtrlC:
			close(app.quit)
		case tcell.KeyUp:
			if app.selectedRow > 0 {
				app.selectedRow--
				if app.selectedRow < app.scrollPos {
					app.scrollPos = app.selectedRow
				}
			}
		case tcell.KeyDown:
			if app.selectedRow < len(app.processes)-1 {
				app.selectedRow++
				_, height := app.screen.Size()
				headerOffset := app.calculateHeaderOffset()
				visibleRows := height - headerOffset - 1 // -1 for footer
				if app.selectedRow >= app.scrollPos+visibleRows {
					app.scrollPos = app.selectedRow - visibleRows + 1
				}
			}
		case tcell.KeyPgUp:
			_, height := app.screen.Size()
			headerOffset := app.calculateHeaderOffset()
			visibleRows := height - headerOffset - 1 // -1 for footer
			app.selectedRow -= visibleRows
			if app.selectedRow < 0 {
				app.selectedRow = 0
			}
			app.scrollPos = app.selectedRow
		case tcell.KeyPgDn:
			_, height := app.screen.Size()
			headerOffset := app.calculateHeaderOffset()
			visibleRows := height - headerOffset - 1 // -1 for footer
			app.selectedRow += visibleRows
			if app.selectedRow >= len(app.processes) {
				app.selectedRow = len(app.processes) - 1
			}
			if app.selectedRow >= app.scrollPos+visibleRows {
				app.scrollPos = app.selectedRow - visibleRows + 1
			}
		case tcell.KeyHome:
			app.selectedRow = 0
			app.scrollPos = 0
		case tcell.KeyEnd:
			app.selectedRow = len(app.processes) - 1
			_, height := app.screen.Size()
			headerOffset := app.calculateHeaderOffset()
			visibleRows := height - headerOffset - 1 // -1 for footer
			if app.selectedRow >= visibleRows {
				app.scrollPos = app.selectedRow - visibleRows + 1
			}
		case tcell.KeyRune:
			switch ev.Rune() {
			case 'q', 'Q':
				close(app.quit)
			case 'c', 'C':
				app.sortBy = "cpu"
				app.updateProcesses() // Update immediately
			case 'm', 'M':
				app.sortBy = "mem"
				app.updateProcesses() // Update immediately
			case 'p', 'P':
				app.sortBy = "pid"
				app.updateProcesses() // Update immediately
			case 'n', 'N':
				app.sortBy = "name"
				app.updateProcesses() // Update immediately
			case 'k', 'K':
				// Kill process (requires confirmation)
				if app.selectedRow < len(app.processes) {
					app.killProcess(app.processes[app.selectedRow].PID)
				}
			}
		}
	case *tcell.EventResize:
		app.screen.Sync()
	}
}

func (app *App) killProcess(pid int) {
	// This is a placeholder - in a real implementation, you'd show a confirmation dialog
	// For now, we'll just send SIGTERM
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		// Handle error - could show a message
	}
}

func (app *App) collectData() {
	// Ticker for CPU/memory updates (once per second)
	systemTicker := time.NewTicker(1 * time.Second)
	defer systemTicker.Stop()
	
	// Slower ticker for process list (once per 2 seconds)
	processTicker := time.NewTicker(2 * time.Second)
	defer processTicker.Stop()

	// Initial collection
	app.updateData()

	for {
		select {
		case <-app.quit:
			return
		case <-systemTicker.C:
			app.updateSystemInfo()
		case <-processTicker.C:
			app.updateProcesses()
		}
	}
}

func (app *App) updateSystemInfo() {
	// Get system info only (CPU, memory)
	sysInfo, err := app.collector.GetSystemInfo()
	if err == nil {
		app.systemInfo = sysInfo
	}
	
	// Trigger redraw
	select {
	case app.redraw <- true:
	default:
		// Don't block if channel is full
	}
}

func (app *App) updateProcesses() {
	// Get process list
	processes, err := app.collector.GetProcesses()
	if err == nil {
		// Sort processes
		switch app.sortBy {
		case "cpu":
			sort.Slice(processes, func(i, j int) bool {
				return processes[i].CPU > processes[j].CPU
			})
		case "mem":
			sort.Slice(processes, func(i, j int) bool {
				return processes[i].Memory > processes[j].Memory
			})
		case "pid":
			sort.Slice(processes, func(i, j int) bool {
				return processes[i].PID < processes[j].PID
			})
		case "name":
			sort.Slice(processes, func(i, j int) bool {
				return processes[i].Command < processes[j].Command
			})
		}
		app.processes = processes
	}
	
	// Trigger redraw
	select {
	case app.redraw <- true:
	default:
		// Don't block if channel is full
	}
}

func (app *App) updateData() {
	app.updateSystemInfo()
	app.updateProcesses()
}

func (app *App) draw() {
	app.screen.Clear()
	width, height := app.screen.Size()

	// Draw header
	app.drawHeader(width)

	// Draw system info
	y := app.drawSystemInfo(width)
	y++ // Extra line between memory gauge and process header

	// Draw process list header
	headerStyle := tcell.StyleDefault.Background(tcell.ColorNavy).Foreground(tcell.ColorWhite)
	header := fmt.Sprintf("  %7s %-18s %3s %3s %5s %5s %7s %5s %8s %-5s %s",
		"PID", "USER", "PRI", "NI", "CPU%", "MEM%", "VSZ", "RSS", "TIME+", "STATE", "COMMAND")
	// Draw full width background
	for i := 0; i < width; i++ {
		app.screen.SetContent(i, y, ' ', nil, headerStyle)
	}
	app.drawText(0, y, width, header, headerStyle)
	y++

	// Draw processes
	visibleRows := height - y - 1 // -1 to account for footer only
	for i := 0; i < visibleRows && i+app.scrollPos < len(app.processes); i++ {
		proc := app.processes[i+app.scrollPos]
		style := tcell.StyleDefault

		if i+app.scrollPos == app.selectedRow {
			style = style.Reverse(true)
		}

		// Color based on state
		switch proc.State {
		case "R", "D":
			style = style.Foreground(tcell.ColorGreen)
		case "S":
			style = style.Foreground(tcell.ColorWhite)
		case "Z":
			style = style.Foreground(tcell.ColorRed)
		case "T":
			style = style.Foreground(tcell.ColorYellow)
		}

		if i+app.scrollPos == app.selectedRow {
			style = style.Reverse(true)
		}

		// Truncate username if too long
		username := proc.Username
		if len(username) > 18 {
			username = username[:17] + "+"
		}
		
		// Format state with special padding rules
		state := proc.State
		if len(state) <= 3 {
			// Left-align within 3 characters first
			state = fmt.Sprintf("%-3s", state)
		}
		// Then center the 3-char string within 5 characters
		if len(state) == 3 {
			state = fmt.Sprintf(" %s ", state) // Add 1 space on each side
		} else {
			state = fmt.Sprintf("%-5s", state) // Just pad to 5 if longer
		}
		
		line := fmt.Sprintf("  %7d %-18s %3d %3d %5.1f %5.1f %7d %5d %8s %s %s",
			proc.PID, username, proc.Priority, proc.Nice, proc.CPU, proc.Memory,
			proc.VSZ/1024, proc.RSS/1024, formatCPUTime(proc.CPUTime), state, proc.Command)

		// Pad line to full width for selection bar
		if len(line) < width {
			line = line + strings.Repeat(" ", width-len(line))
		} else if len(line) > width {
			line = line[:width-3] + "..."
		}

		// Draw the full line with selection highlighting
		if i+app.scrollPos == app.selectedRow {
			// Draw full width selection bar
			for x := 0; x < width; x++ {
				ch := ' '
				if x < len(line) {
					ch = rune(line[x])
				}
				app.screen.SetContent(x, y+i, ch, nil, style)
			}
		} else {
			app.drawText(0, y+i, width, line, style)
		}
	}

	// Draw footer
	app.drawFooter(height-1, width)

	app.screen.Show()
}

func getOSInfo() string {
	// Try to get macOS version
	cmd := exec.Command("sw_vers", "-productVersion")
	version, err := cmd.Output()
	if err == nil {
		ver := strings.TrimSpace(string(version))
		// Get kernel version
		cmd = exec.Command("uname", "-r")
		kernel, err := cmd.Output()
		if err == nil {
			kern := strings.TrimSpace(string(kernel))
			return fmt.Sprintf("(macOS %s, Darwin %s)", ver, kern)
		}
		return fmt.Sprintf("(macOS %s)", ver)
	}
	return "(darwin)"
}

func getLinuxOSInfo() string {
	// Try to get distribution name from /etc/os-release
	var distro string
	if data, err := ioutil.ReadFile("/etc/os-release"); err == nil {
		lines := strings.Split(string(data), "\n")
		for _, line := range lines {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				distro = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), "\"")
				break
			}
		}
	}
	
	// Get kernel version
	cmd := exec.Command("uname", "-r")
	kernel, err := cmd.Output()
	if err == nil && distro != "" {
		kern := strings.TrimSpace(string(kernel))
		// Shorten distro name if too long
		if len(distro) > 20 {
			distro = distro[:17] + "..."
		}
		return fmt.Sprintf("(%s, %s)", distro, kern)
	} else if err == nil {
		kern := strings.TrimSpace(string(kernel))
		return fmt.Sprintf("(Linux %s)", kern)
	}
	return "(linux)"
}

func getFreeBSDOSInfo() string {
	// Get FreeBSD version and kernel
	cmd := exec.Command("uname", "-r")
	kernel, err := cmd.Output()
	if err == nil {
		kern := strings.TrimSpace(string(kernel))
		return fmt.Sprintf("(FreeBSD %s)", kern)
	}
	return "(freebsd)"
}

func (app *App) drawHeader(width int) {
	// Left: hmop (with 2 char left margin)
	left := "hmop"
	app.drawText(2, 0, len(left), left, tcell.StyleDefault.Foreground(tcell.ColorGreen).Bold(true))
	
	// Center: hostname - uptime
	hostname, _ := os.Hostname()
	uptimeStr := formatDuration(app.systemInfo.Uptime)
	center := fmt.Sprintf("%s - Uptime: %s", hostname, uptimeStr)
	centerStart := (width - len(center)) / 2
	app.drawText(centerStart, 0, len(center), center, tcell.StyleDefault.Foreground(tcell.ColorGreen).Bold(true))
	
	// Right: OS with version (with 2 char right margin)
	var osInfo string
	if runtime.GOOS == "darwin" {
		osInfo = getOSInfo()
	} else if runtime.GOOS == "linux" {
		// Try to get Linux distribution and kernel info
		osInfo = getLinuxOSInfo()
	} else if runtime.GOOS == "freebsd" {
		osInfo = getFreeBSDOSInfo()
	} else {
		osInfo = fmt.Sprintf("(%s)", runtime.GOOS)
	}
	rightStart := width - len(osInfo) - 2
	if rightStart < 0 {
		rightStart = 0
	}
	app.drawText(rightStart, 0, len(osInfo), osInfo, tcell.StyleDefault.Foreground(tcell.ColorGreen).Bold(true))
}

func (app *App) drawSystemInfo(width int) int {
	y := 1  // Start at row 1 instead of row 2

	// First row: CPU, Load, Tasks (3 fields aligned like header)
	cpuInfo := fmt.Sprintf("CPU: %d cores @ %.1f%%", app.systemInfo.CPUCores, app.systemInfo.CPUUsage)
	loadInfo := fmt.Sprintf("Load: %.2f %.2f %.2f",
		app.systemInfo.LoadAvg[0], app.systemInfo.LoadAvg[1], app.systemInfo.LoadAvg[2])
	tasksInfo := fmt.Sprintf("Tasks: %d, %d thr; %d running",
		app.systemInfo.TotalTasks, app.systemInfo.TotalThreads, app.systemInfo.RunningTasks)

	// Left-aligned (like hmop in header)
	app.drawText(2, y, len(cpuInfo), cpuInfo, tcell.StyleDefault)
	
	// Center-aligned (like hostname in header)
	loadStart := (width - len(loadInfo)) / 2
	app.drawText(loadStart, y, len(loadInfo), loadInfo, tcell.StyleDefault.Bold(true))
	
	// Right-aligned (like OS in header)
	tasksStart := width - len(tasksInfo) - 2
	app.drawText(tasksStart, y, len(tasksInfo), tasksInfo, tcell.StyleDefault)
	y++
	
	// Keep empty line for visual spacing
	y++

	// CPU bars for each core
	if len(app.systemInfo.CPUCoreUsage) > 0 {
		y = app.drawCPUBars(2, y, width-3)
		y++ // Extra space after CPU bars
	}

	// Memory row
	memUsed := app.systemInfo.MemoryTotal - app.systemInfo.MemoryFree - app.systemInfo.MemoryBuffer - app.systemInfo.MemoryCache
	memPercent := 0.0
	if app.systemInfo.MemoryTotal > 0 {
		memPercent = float64(memUsed) / float64(app.systemInfo.MemoryTotal) * 100
	}
	memInfo := fmt.Sprintf("Mem: %s/%s (%.1f%%)",
		formatBytes(memUsed*1024), formatBytes(app.systemInfo.MemoryTotal*1024), memPercent)

	swapPercent := 0.0
	if app.systemInfo.SwapTotal > 0 {
		swapPercent = float64(app.systemInfo.SwapUsed) / float64(app.systemInfo.SwapTotal) * 100
	}
	swapInfo := fmt.Sprintf("Swap: %s/%s (%.1f%%)",
		formatBytes(app.systemInfo.SwapUsed*1024), formatBytes(app.systemInfo.SwapTotal*1024), swapPercent)

	app.drawText(2, y, width/2, memInfo, tcell.StyleDefault)
	app.drawText(width/2 + 2, y, width/2, swapInfo, tcell.StyleDefault)
	y++

	// Draw memory bar
	app.drawMemoryBar(2, y, width-3, memPercent)
	y++

	return y
}

func (app *App) drawMemoryBar(x, y, width int, percent float64) {
	filled := int(float64(width) * percent / 100)
	style := tcell.StyleDefault

	// Color based on usage
	if percent > 90 {
		style = style.Foreground(tcell.ColorRed)
	} else if percent > 70 {
		style = style.Foreground(tcell.ColorYellow)
	} else {
		style = style.Foreground(tcell.ColorGreen)
	}

	app.screen.SetContent(x, y, '[', nil, tcell.StyleDefault)
	for i := 1; i < width-1; i++ {
		if i <= filled {
			app.screen.SetContent(x+i, y, '█', nil, style)
		} else {
			app.screen.SetContent(x+i, y, '░', nil, tcell.StyleDefault.Foreground(tcell.ColorGray))
		}
	}
	app.screen.SetContent(x+width-1, y, ']', nil, tcell.StyleDefault)
}

func (app *App) drawCPUBars(x, startY, totalWidth int) int {
	y := startY
	cores := len(app.systemInfo.CPUCoreUsage)
	
	if cores == 0 {
		return y
	}

	// Calculate layout - determine number of columns
	var columns, rowsPerColumn int
	
	if cores <= 4 {
		columns = 1
		rowsPerColumn = cores
	} else if cores <= 8 {
		columns = 2
		rowsPerColumn = (cores + 1) / 2
	} else if cores % 3 == 0 {
		// For core counts divisible by 3, use 3 columns
		columns = 3
		rowsPerColumn = cores / 3
	} else if cores % 4 == 0 {
		// For core counts divisible by 4, use 4 columns
		columns = 4
		rowsPerColumn = cores / 4
	} else {
		// Default to 2 columns
		columns = 2
		rowsPerColumn = (cores + 1) / 2
	}
	
	// Adjust columns based on terminal width
	// Account for extra space for right columns
	extraSpace := 0
	if columns > 1 {
		extraSpace = columns - 1 // 1 extra char for each column after the first
	}
	barWidth := (totalWidth - (columns - 1) * 2 - extraSpace) / columns
	if barWidth < 26 && columns > 1 { // Reduced from 27 to 26 since we need 1 less char
		// Not enough space, reduce columns
		columns = 1
		rowsPerColumn = cores
		barWidth = totalWidth
	}

	maxY := y
	
	// Draw CPUs column by column (like htop)
	for col := 0; col < columns; col++ {
		for row := 0; row < rowsPerColumn; row++ {
			cpuIndex := col * rowsPerColumn + row
			if cpuIndex >= cores {
				break
			}
			
			currentY := y + row
			// Move right columns one char to the right
			columnOffset := 0
			if col > 0 {
				columnOffset = 1
			}
			xPos := x + col * (barWidth + 2) + columnOffset
			usage := app.systemInfo.CPUCoreUsage[cpuIndex]
			
			// Draw label and bar
			label := fmt.Sprintf("CPU%d", cpuIndex)
			if len(label) > 5 {
				label = label[:5]
			}
			
			// Draw label
			app.drawText(xPos, currentY, 5, label, tcell.StyleDefault)
			
			// Draw bar (leave space for label and percentage)
			barStart := xPos + 6
			// Reduced from 14 to 13 to make bars 1 char longer
			barLength := barWidth - 13 // 6 for label, 6 for percentage, 1 for spacing
			if barLength > 0 {
				app.drawCPUBar(barStart, currentY, barLength, usage)
				
				// Draw percentage with ##.##% format (6 chars total)
				pct := fmt.Sprintf("%5.2f%%", usage)
				app.drawText(barStart + barLength + 1, currentY, 6, pct, tcell.StyleDefault)
			}
			
			if currentY > maxY {
				maxY = currentY
			}
		}
	}
	
	return maxY + 1
}

// calculateHeaderOffset returns the line number where the process header appears
func (app *App) calculateHeaderOffset() int {
	// Start with fixed lines:
	// Line 0: Header (hmop, hostname-uptime, OS)
	// Line 1: CPU/Load/Tasks
	// Line 2: Empty (visual spacing)
	offset := 3
	
	// Add CPU bar lines
	cores := app.systemInfo.CPUCores
	if cores > 0 {
		// Calculate rows based on column layout (same logic as drawCPUBars)
		var rowsPerColumn int
		if cores <= 4 {
			rowsPerColumn = cores
		} else if cores <= 8 {
			rowsPerColumn = (cores + 1) / 2
		} else if cores % 3 == 0 {
			rowsPerColumn = cores / 3
		} else if cores % 4 == 0 {
			rowsPerColumn = cores / 4
		} else {
			rowsPerColumn = (cores + 1) / 2
		}
		offset += rowsPerColumn
		offset++ // Extra space after CPU bars
	}
	
	// Add remaining fixed lines:
	// Memory/Swap row
	offset++
	// Memory bar
	offset++
	// Extra line between memory bar and process header
	offset++
	// Process header itself
	offset++
	
	return offset
}

func (app *App) drawCPUBar(x, y, width int, percent float64) {
	filled := int(float64(width) * percent / 100)
	
	// Color based on usage
	style := tcell.StyleDefault
	if percent > 90 {
		style = style.Foreground(tcell.ColorRed)
	} else if percent > 70 {
		style = style.Foreground(tcell.ColorYellow)
	} else if percent > 50 {
		style = style.Foreground(tcell.ColorAliceBlue)
	} else {
		style = style.Foreground(tcell.ColorGreen)
	}

	for i := 0; i < width; i++ {
		if i < filled {
			app.screen.SetContent(x+i, y, '▊', nil, style)
		} else {
			app.screen.SetContent(x+i, y, '░', nil, tcell.StyleDefault.Foreground(tcell.ColorGray))
		}
	}
}

func (app *App) drawFooter(y, width int) {
	help := "Q:Quit │ C:CPU │ M:Memory │ P:PID │ N:Name │ K:Kill │ ↑↓ │ PgUp/Dn"
	style := tcell.StyleDefault.Background(tcell.ColorNavy).Foreground(tcell.ColorSilver)
	// Fill entire width with background
	for i := 0; i < width; i++ {
		app.screen.SetContent(i, y, ' ', nil, style)
	}
	// Draw text with 2-char left margin
	app.drawText(2, y, width-2, help, style)
}

func (app *App) drawText(x, y, maxWidth int, text string, style tcell.Style) {
	runes := []rune(text)
	for i := 0; i < len(runes) && i < maxWidth; i++ {
		app.screen.SetContent(x+i, y, runes[i], nil, style)
	}
}

func (app *App) drawLine(x, y, width int) {
	for i := 0; i < width; i++ {
		app.screen.SetContent(x+i, y, '─', nil, tcell.StyleDefault.Foreground(tcell.ColorGray))
	}
}

// Helper functions
func formatBytes(bytes uint64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)

	switch {
	case bytes >= GB:
		return fmt.Sprintf("%.1fG", float64(bytes)/GB)
	case bytes >= MB:
		return fmt.Sprintf("%.1fM", float64(bytes)/MB)
	case bytes >= KB:
		return fmt.Sprintf("%.1fK", float64(bytes)/KB)
	default:
		return fmt.Sprintf("%dB", bytes)
	}
}

func formatDuration(d time.Duration) string {
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60

	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	} else if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

func formatCPUTime(d time.Duration) string {
	// Format CPU time as MM:SS or HH:MM:SS for TIME+ column (8 chars wide)
	totalSeconds := int(d.Seconds())
	hours := totalSeconds / 3600
	minutes := (totalSeconds % 3600) / 60
	seconds := totalSeconds % 60
	
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, minutes, seconds)
	}
	return fmt.Sprintf("%d:%02d", minutes, seconds)
}
