package telemetry

import (
	"log"
	"sync"
	"time"
)

const (
	// errorBoundPerIssue is how many error events one Sentry issue may send per
	// window. The first event of each window is always one of them.
	errorBoundPerIssue = 4
	// errorBoundWindow is how long one key's window lasts. It starts at the
	// key's first event of the window.
	errorBoundWindow = time.Hour
	// errorBoundMaxKeys caps the tracked keys. The keys are route templates
	// and statuses, a closed set, so the cap only bounds memory.
	errorBoundMaxKeys = 1024
)

// errorBucket is one key's current window.
type errorBucket struct {
	start time.Time // first event of the window
	sent  int       // events sent in the window
	held  int       // events held back in the window
}

// errorLimiter decides which error events leave the process. Each key is one
// Sentry issue (see scrubEvent), so a key gets errorBoundPerIssue sends per
// window. The zero value is ready to use. Its mutex is taken only on the error
// path, never for a successful request.
type errorLimiter struct {
	mu      sync.Mutex
	now     func() time.Time // nil means time.Now().UTC()
	buckets map[string]*errorBucket
}

// admit reports whether an error event for key is sent. heldBack counts the
// events held back for key in its previous window. It is set only on the first
// event of a new window, and it is 0 otherwise.
func (l *errorLimiter) admit(key string) (send bool, heldBack int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if l.buckets == nil {
		l.buckets = make(map[string]*errorBucket)
	}
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= errorBoundMaxKeys {
			l.dropEnded(now)
		}
		if len(l.buckets) >= errorBoundMaxKeys {
			// Every tracked key is still in its window. Send this event
			// unbounded and do not track its key.
			return true, 0
		}
		l.buckets[key] = &errorBucket{start: now, sent: 1}
		return true, 0
	}
	if now.Sub(b.start) >= errorBoundWindow {
		heldBack = b.held
		if heldBack > 0 {
			log.Printf("telemetry.sentry_events_held key=%q held=%d", key, heldBack)
		}
		*b = errorBucket{start: now, sent: 1}
		return true, heldBack
	}
	if b.sent < errorBoundPerIssue {
		b.sent++
		return true, 0
	}
	b.held++
	if b.held == 1 {
		log.Printf("telemetry.sentry_events_bounded key=%q bound=%d", key, errorBoundPerIssue)
	}
	return false, 0
}

// dropEnded forgets the keys whose window has ended.
func (l *errorLimiter) dropEnded(now time.Time) {
	for key, b := range l.buckets {
		if now.Sub(b.start) >= errorBoundWindow {
			delete(l.buckets, key)
		}
	}
}

func (l *errorLimiter) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now().UTC()
}
