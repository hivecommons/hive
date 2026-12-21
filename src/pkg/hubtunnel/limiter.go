package hubtunnel

import (
	"sync"
	"time"
)

// limiter is a token bucket over bytes. reserve never blocks: it returns how
// long the caller must wait, so the caller can also stop on session close.
type limiter struct {
	mu     sync.Mutex
	rate   float64 // bytes per second
	burst  float64
	tokens float64
	last   time.Time
}

func newLimiter(bytesPerSecond int) *limiter {
	burst := max(float64(bytesPerSecond)/10, maxChunk)
	return &limiter{rate: float64(bytesPerSecond), burst: burst, tokens: burst, last: time.Now()}
}

// reserve charges n bytes and returns the delay before they may be sent.
func (l *limiter) reserve(n int) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
	l.last = now
	l.tokens -= float64(n)
	if l.tokens >= 0 {
		return 0
	}
	return time.Duration(-l.tokens / l.rate * float64(time.Second))
}
