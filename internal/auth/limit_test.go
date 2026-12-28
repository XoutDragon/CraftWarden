package auth

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestDelayAndLimiter(t *testing.T) {
	if d := (attempts{n: 4}).delay(); d != 0 {
		t.Error(d)
	}
	if d := (attempts{n: 7}).delay(); d != 4*time.Second {
		t.Error(d)
	}
	if d := (attempts{n: 1000}).delay(); d != 5*time.Minute {
		t.Error(d)
	}
	if a, b := limitKeys("", "2001:db8::1")[0], limitKeys("", "2001:db8::ffff")[0]; a != b {
		t.Error("addresses in one /64 are counted apart", a, b)
	}
	// Sent all at once, only the free attempts get through.
	l := newLimiter(time.Now)
	var wg sync.WaitGroup
	var mu sync.Mutex
	through := 0
	for range 100 {
		wg.Go(func() {
			if l.begin(limitKeys("admin", "10.0.0.1")) == 0 {
				mu.Lock()
				through++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if through != 5 {
		t.Fatalf("%d attempts got through", through)
	}
}

func TestFloodKeepsTheCountsThatMatter(t *testing.T) {
	now := time.Now()
	l := newLimiter(func() time.Time { return now })
	l.seen["name:admin"] = attempts{n: 14, last: now}
	for i := range 3 * maxTracked {
		l.begin([]string{fmt.Sprint("name:flood", i)})
	}
	if n := l.seen["name:admin"].n; n != 14 {
		t.Errorf("admin's count fell to %d", n)
	}
	if len(l.seen) > maxTracked {
		t.Errorf("%d entries", len(l.seen))
	}
}

// A right password leaves the address waiting no longer than before it, and a
// typed name can't use up an account's codes.
func TestRightPasswordAddsNoWait(t *testing.T) {
	now := time.Now()
	l := newLimiter(func() time.Time { return now })
	for range 14 {
		now = now.Add(maxDelay)
		l.begin(limitKeys("someone", "10.0.0.1"))
	}
	now = now.Add(maxDelay)
	if l.begin(limitKeys("helper", "10.0.0.1")) != 0 {
		t.Fatal("still waiting")
	}
	l.succeed(limitKeys("helper", "10.0.0.1"))
	if wait := l.begin(codeKeys("helper", "10.0.0.1")); wait != 0 {
		t.Error("the code has to wait", wait)
	}
	for _, typed := range limitKeys("code:helper", "10.0.0.2")[1:] {
		if typed == codeKeys("helper", "10.0.0.2")[1] {
			t.Error("a typed name counts against the codes")
		}
	}
}
