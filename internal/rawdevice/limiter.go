package rawdevice

import (
	"sync"
	"time"
)

// ipLimiterMaxEntries bounds the number of per-IP token buckets kept in memory.
// Entries which stayed idle longer than ipLimiterIdleTTL are swept lazily on
// Allow, and the oldest entry is evicted when the map is still full, so the
// limiter can never grow without bound.
const (
	ipLimiterMaxEntries = 16384
	ipLimiterIdleTTL    = time.Minute
)

// tokenBucket is a bounded token bucket without a background goroutine. All
// state is fixed size; nil buckets always allow, which keeps disabled limits
// allocation free.
type tokenBucket struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

// newTokenBucket returns nil when ratePerSecond is not positive, otherwise a
// bucket starting full so short bursts up to burst are allowed.
func newTokenBucket(ratePerSecond, burst int, now time.Time) *tokenBucket {
	if ratePerSecond <= 0 {
		return nil
	}
	if burst < 1 {
		burst = 1
	}
	return &tokenBucket{
		rate:   float64(ratePerSecond),
		burst:  float64(burst),
		tokens: float64(burst),
		last:   now,
	}
}

// Allow reports whether one token is available at now and consumes it.
func (b *tokenBucket) Allow(now time.Time) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * b.rate
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

type ipBucket struct {
	tokens float64
	last   time.Time
}

// ipRateLimiter limits connection attempts per client IP. Buckets are created
// on demand and kept in a bounded, lazily swept map.
type ipRateLimiter struct {
	rate      float64
	burst     float64
	mu        sync.Mutex
	buckets   map[string]*ipBucket
	lastSweep time.Time
}

func newIPRateLimiter(ratePerSecond int) *ipRateLimiter {
	if ratePerSecond <= 0 {
		return nil
	}
	return &ipRateLimiter{
		rate:    float64(ratePerSecond),
		burst:   float64(ratePerSecond),
		buckets: make(map[string]*ipBucket),
	}
}

// Allow reports whether one token is available for ip at now.
func (l *ipRateLimiter) Allow(ip string, now time.Time) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweepLocked(now)
	b := l.buckets[ip]
	if b == nil {
		if len(l.buckets) >= ipLimiterMaxEntries {
			l.evictOldestLocked()
		}
		b = &ipBucket{tokens: l.burst, last: now}
		l.buckets[ip] = b
	} else if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// sweepLocked drops buckets which were idle for longer than ipLimiterIdleTTL.
// It runs at most once per second and only while Allow holds the lock.
func (l *ipRateLimiter) sweepLocked(now time.Time) {
	if now.Sub(l.lastSweep) < time.Second {
		return
	}
	l.lastSweep = now
	for ip, b := range l.buckets {
		if now.Sub(b.last) > ipLimiterIdleTTL {
			delete(l.buckets, ip)
		}
	}
}

// evictOldestLocked removes the least recently used bucket to keep the map
// bounded even when new IPs keep arriving.
func (l *ipRateLimiter) evictOldestLocked() {
	var oldestIP string
	var oldest time.Time
	for ip, b := range l.buckets {
		if oldestIP == "" || b.last.Before(oldest) {
			oldestIP = ip
			oldest = b.last
		}
	}
	if oldestIP != "" {
		delete(l.buckets, oldestIP)
	}
}
