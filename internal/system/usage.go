package system

import (
	"strconv"
	"strings"
	"time"
)

// parsePS reads the output of macOS "ps -o time=,rss=": CPU time as
// [[days-]hours:]minutes:seconds.hundredths, then resident memory in KiB.
func parsePS(out string) (cpu time.Duration, rss int64, ok bool) {
	f := strings.Fields(out)
	if len(f) != 2 {
		return 0, 0, false
	}
	days, clock, found := strings.Cut(f[0], "-")
	if !found {
		days, clock = "0", f[0]
	}
	d, err := strconv.Atoi(days)
	if err != nil {
		return 0, 0, false
	}
	seconds := 0.0
	for _, part := range strings.Split(clock, ":") {
		// Some locales print a decimal comma.
		n, err := strconv.ParseFloat(strings.Replace(part, ",", ".", 1), 64)
		if err != nil {
			return 0, 0, false
		}
		seconds = seconds*60 + n
	}
	kb, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return time.Duration(d)*24*time.Hour + time.Duration(seconds*float64(time.Second)), kb * 1024, true
}
