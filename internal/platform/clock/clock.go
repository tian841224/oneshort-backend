// Package clock is the only source of "now" outside main. domain and app code must
// receive time from a Clock (or a now parameter) instead of calling time.Now().
package clock

import "time"

// Clock returns the current time in UTC.
type Clock interface {
	Now() time.Time
}

// System is the production clock.
type System struct{}

// Now returns the current UTC time.
func (System) Now() time.Time { return time.Now().UTC() }
