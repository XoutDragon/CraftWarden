package system

import (
	"testing"
	"time"
)

func TestParsePS(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"  0:00.25  2048\n": 250 * time.Millisecond,
		"125:30.00 2048":    125*time.Minute + 30*time.Second,
		"1:02:03 2048":      time.Hour + 2*time.Minute + 3*time.Second,
		"2-00:00:01 2048":   48*time.Hour + time.Second,
		"0:01,50 2048":      1500 * time.Millisecond,
	} {
		cpu, rss, ok := parsePS(in)
		if !ok || cpu != want || rss != 2048*1024 {
			t.Errorf("%q gave %v %d %v", in, cpu, rss, ok)
		}
	}
	for _, in := range []string{"", "abc 12", "0:01"} {
		if _, _, ok := parsePS(in); ok {
			t.Errorf("%q was accepted", in)
		}
	}
}
