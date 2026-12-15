package interrogation

import (
	"errors"
	"net/http"
	"sync"
	"time"

	apmodel "github.com/odigos-io/odigos/insights/internal/interrogation/model"
)

const (
	pauseBaseDelay = time.Minute
	pauseMaxDelay  = time.Hour
)

// modelPause pauses every model call after a quota, budget or auth failure,
// so runs do not pile requests on a provider that refuses all of them. It
// lives in memory on the leader: losing it on restart only means one early
// call.
type modelPause struct {
	mu       sync.Mutex
	until    time.Time
	failures int
}

// ModelPausedUntil returns when model calls resume, or zero when not paused.
func (p *modelPause) ModelPausedUntil(now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.Before(p.until) {
		return p.until
	}
	return time.Time{}
}

// NoteModelError records a model failure. A quota, budget or auth failure
// pauses every model call for a backoff that doubles per consecutive failure,
// or for the provider's requested wait when that is longer; any other failure
// is the caller's to retry. It returns when calls resume, or zero.
func (p *modelPause) NoteModelError(err error, now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pause, retryAfter := pausesModelCalls(err); pause {
		p.failures++
		p.until = now.Add(max(pauseDelay(p.failures), retryAfter))
	}
	if now.Before(p.until) {
		return p.until
	}
	return time.Time{}
}

// NoteModelSuccess resets the backoff after a successful call. A pause in
// force at now was recorded after that call was sent, and stays.
func (p *modelPause) NoteModelSuccess(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.Before(p.until) {
		return
	}
	p.failures = 0
	p.until = time.Time{}
}

// pausesModelCalls reports whether err is a quota, budget or auth failure,
// which every later call would hit too, and the provider's requested wait.
func pausesModelCalls(err error) (bool, time.Duration) {
	var httpErr *apmodel.HTTPError
	if !errors.As(err, &httpErr) {
		return false, 0
	}
	if httpErr.QuotaExceeded() || httpErr.StatusCode == http.StatusUnauthorized || httpErr.StatusCode == http.StatusForbidden {
		return true, httpErr.RetryAfter
	}
	return false, 0
}

// pauseDelay doubles from pauseBaseDelay per consecutive failure, capped at
// pauseMaxDelay.
func pauseDelay(failures int) time.Duration {
	d := pauseBaseDelay
	for i := 1; i < failures && d < pauseMaxDelay; i++ {
		d *= 2
	}
	return min(d, pauseMaxDelay)
}
