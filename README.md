# hmop - haitch's monitoring operations

A process viewer / monitor for Unix-like systems. Originally a play on htop (Hisham's top), but this is haitch's mop.
Originally not intended to be used standalone, it's meant to be integrated as one of the pane Views of haitch's muxer in the future.

## STATUS: pre-release, known to build on Mac only at this time.

![screenshot of hmop 0.0.1 pre-release running in Mac Terminal](hmop.png)

## Quick Start

```bash
# Build
./make.sh

# Run
./hmop

# Or build and run
./make.sh run

# macOS users without Xcode can build without CGO
./make.sh build-nocgo
```

## Features

- Real-time process monitoring with CPU and memory usage
- System stats: load average, memory, swap, uptime
- Sort by CPU, memory, PID, or name
- Navigate with arrow keys, PgUp/PgDn, Home/End
- Kill processes with 'K'
- Native performance: uses syscalls, not shell commands
- Cross-platform: Linux, macOS, FreeBSD, and generic Unix

## Controls

- `Q`/`ESC` - Quit
- `↑`/`↓` - Select process
- `PgUp`/`PgDn` - Page up/down
- `Home`/`End` - Jump to first/last
- `C` - Sort by CPU
- `M` - Sort by Memory  
- `P` - Sort by PID
- `N` - Sort by Name
- `K` - Kill selected process

## Platform Support

### Linux
- Direct `/proc` filesystem access
- Most efficient implementation
- Real-time CPU usage calculation
- Detailed memory statistics

### macOS/Darwin
- Native `sysctl` system calls (with CGO)
- Falls back to command-line tools if needed
- Optional CGO-free build available

### FreeBSD
- Native `kinfo_proc` structures
- Direct kernel interfaces
- Efficient process enumeration

### Other Unix Systems
- POSIX-compliant command fallback
- Works on OpenBSD, NetBSD, Solaris, etc.
- Slightly higher overhead but maximum compatibility

## Building

```bash
# Current platform
./make.sh build

# All platforms
./make.sh all

# Install system-wide
./make.sh install
```

## Requirements

- Go 1.21+
- Unix-like OS (Linux, macOS, BSD, etc.)

## License
Apache 2.0

Copyright 2025 haitch <h@ual.fi>
