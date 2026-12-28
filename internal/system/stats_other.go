//go:build !linux && !darwin && !windows

package system

import "time"

func ProcessUsage(int) (cpu time.Duration, rss int64, ok bool) { return 0, 0, false }

func TotalMemoryMB() int { return 0 }
