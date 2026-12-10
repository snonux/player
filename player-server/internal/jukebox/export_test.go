package jukebox

import "time"

// SetClock replaces the engine's clock, so tests can step past loadGrace
// without sleeping.
func (e *Engine) SetClock(now func() time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = now
}
