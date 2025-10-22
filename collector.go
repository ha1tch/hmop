package main

import (
	//	"fmt"
	"os/user"
	"strconv"
	"sync"
)

// userCache caches username lookups
var (
	userCache = make(map[int]string)
	userMutex sync.RWMutex
)

// getUserName returns the username for a given UID, with caching
func getUserName(uid int) string {
	userMutex.RLock()
	if name, ok := userCache[uid]; ok {
		userMutex.RUnlock()
		return name
	}
	userMutex.RUnlock()

	// Look up the user
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return strconv.Itoa(uid)
	}

	userMutex.Lock()
	userCache[uid] = u.Username
	userMutex.Unlock()

	return u.Username
}

// NewProcessCollector creates a platform-specific process collector
func NewProcessCollector() ProcessCollector {
	return newPlatformCollector()
}

// parseCmdline processes command line arguments for display
func parseCmdline(cmdline []string) string {
	if len(cmdline) == 0 {
		return ""
	}
	
	// Join with spaces, but truncate if too long
	result := ""
	for i, arg := range cmdline {
		if i > 0 {
			result += " "
		}
		result += arg
		if len(result) > 256 {
			result = result[:253] + "..."
			break
		}
	}
	return result
}

// parseStateChar converts numeric state to character representation
func parseStateChar(state int) string {
	// Common state mappings across Unix systems
	switch state {
	case 1:
		return "S" // Sleeping
	case 2:
		return "R" // Running
	case 3:
		return "T" // Stopped
	case 4:
		return "Z" // Zombie
	case 5:
		return "D" // Disk wait
	default:
		return "?"
	}
}
