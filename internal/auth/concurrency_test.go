package auth

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentWrongPasswordLoginsAreReserved(t *testing.T) {
	svc, st, _ := newTestService(t)
	st.addUser("a@example.com", "editor", true)
	before := runtime.NumGoroutine()

	const n = 40
	var invalid, limited, other atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.Login(context.Background(), LoginInput{Email: "a@example.com", Password: "wrong", Client: "7.7.7.7"})
			switch {
			case errors.Is(err, ErrInvalidCredentials):
				invalid.Add(1)
			case errors.Is(err, ErrRateLimited):
				limited.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := st.lookups.Load(); got > 5 {
		t.Fatalf("%d attempts reached credential evaluation, want <= 5", got)
	}
	if invalid.Load() != 5 || limited.Load() != n-5 || other.Load() != 0 {
		t.Fatalf("invalid=%d limited=%d other=%d", invalid.Load(), limited.Load(), other.Load())
	}
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutine leak: before=%d after=%d", before, after)
	}
}

func TestLimiterReserveIsAtomicAndRolling(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(5, time.Minute, 100, func() time.Time { return now })
	var granted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Reserve("k") {
				granted.Add(1)
			}
		}()
	}
	wg.Wait()
	if granted.Load() != 5 {
		t.Fatalf("granted %d", granted.Load())
	}
	now = now.Add(61 * time.Second)
	if !l.Reserve("k") {
		t.Fatal("window should have expired")
	}
	l.Reset("k")
	for i := 0; i < 5; i++ {
		if !l.Reserve("k") {
			t.Fatal("reset should clear reservations")
		}
	}
}

func TestWorkGateBoundsConcurrencyAndTimesOut(t *testing.T) {
	g := newWorkGate(2, 5*time.Second)
	var cur, max atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := g.Do(context.Background(), func() {
				c := cur.Add(1)
				for {
					m := max.Load()
					if c <= m || max.CompareAndSwap(m, c) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				cur.Add(-1)
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if max.Load() != 2 {
		t.Fatalf("max overlap %d, want 2", max.Load())
	}

	g = newWorkGate(2, 50*time.Millisecond)
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		go func() { _ = g.Do(context.Background(), func() { started <- struct{}{}; <-release }) }()
	}
	<-started
	<-started
	t0 := time.Now()
	if err := g.Do(context.Background(), func() { t.Error("must not run") }); !errors.Is(err, ErrPasswordServiceBusy) {
		t.Fatalf("timeout err %v", err)
	}
	if time.Since(t0) > time.Second {
		t.Fatal("wait not bounded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g.wait = time.Minute
	if err := g.Do(ctx, func() { t.Error("must not run") }); !errors.Is(err, ErrPasswordServiceBusy) {
		t.Fatalf("cancel err %v", err)
	}
	close(release)
}

func TestProductionArgonGateCapacity(t *testing.T) {
	if cap(argonGate.slots) != 2 || argonGate.wait != 2*time.Second {
		t.Fatalf("gate cap=%d wait=%v", cap(argonGate.slots), argonGate.wait)
	}
}

func TestLoginRespondsBusyWhenPasswordServiceSaturated(t *testing.T) {
	h := newHarness(t)
	old := argonGate
	argonGate = newWorkGate(1, 30*time.Millisecond)
	defer func() { argonGate = old }()
	release := make(chan struct{})
	started := make(chan struct{})
	go func() { _ = argonGate.Do(context.Background(), func() { close(started); <-release }) }()
	<-started
	defer close(release)

	for _, email := range []string{"editor@example.com", "nobody@example.com"} {
		w := h.do("POST", "/v1/auth/login", `{"email":"`+email+`","password":"x"}`, nil)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"password_service_busy"`) {
			t.Fatalf("%s: %d %s", email, w.Code, w.Body)
		}
	}
}
