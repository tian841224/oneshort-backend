package testkit

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// Clock is a manually advanced clock for tests. The zero value starts at a fixed instant.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// DefaultNow is the starting instant of NewClock: a Monday in Asia/Taipei afternoon (UTC).
var DefaultNow = time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)

// NewClock returns a Clock starting at DefaultNow.
func NewClock() *Clock { return &Clock{now: DefaultNow} }

// Now implements clock.Clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now.IsZero() {
		c.now = DefaultNow
	}
	return c.now
}

// Set moves the clock to t.
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

// Advance moves the clock forward by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now.IsZero() {
		c.now = DefaultNow
	}
	c.now = c.now.Add(d)
}

// RequireCode asserts that err is an *apperr.Error with the given code.
// Tests compare codes, never messages.
func RequireCode(t testing.TB, err error, code string) {
	t.Helper()
	require.Error(t, err)
	got := apperr.CodeOf(err)
	require.Equalf(t, code, got, "error = %v", err)
}

// RunConcurrently starts n goroutines that call fn(i) at the same moment and returns
// their errors in order. Use it for exclusivity, capacity and version races.
func RunConcurrently(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}()
	}
	close(start)
	wg.Wait()
	return errs
}
