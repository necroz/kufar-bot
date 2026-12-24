package telegram

import (
	"sync"
	"time"
)

const (
	rateLimitBurst    = 5.0
	rateLimitRefill   = 1.0 // токенов в секунду
	rateBucketIdleTTL = 10 * time.Minute
	rateCleanupPeriod = time.Minute
)

type rateBucket struct {
	tokens float64
	last   time.Time
}

// rateLimiter — token bucket на пользователя: burst 5, пополнение 1 токен/сек.
type rateLimiter struct {
	mu          sync.Mutex
	buckets     map[int64]*rateBucket
	now         func() time.Time
	lastCleanup time.Time
}

func newRateLimiter(now func() time.Time) *rateLimiter {
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{
		buckets: make(map[int64]*rateBucket),
		now:     now,
	}
}

// Allow проверяет и списывает один токен пользователя.
func (l *rateLimiter) Allow(userID int64) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if l.lastCleanup.IsZero() {
		l.lastCleanup = now
	} else if now.After(l.lastCleanup) && now.Sub(l.lastCleanup) >= rateCleanupPeriod {
		for id, bucket := range l.buckets {
			if now.Sub(bucket.last) > rateBucketIdleTTL {
				delete(l.buckets, id)
			}
		}
		l.lastCleanup = now
	}

	bucket, ok := l.buckets[userID]
	if !ok {
		bucket = &rateBucket{tokens: rateLimitBurst, last: now}
		l.buckets[userID] = bucket
	}
	if elapsed := now.Sub(bucket.last); elapsed > 0 {
		bucket.tokens += elapsed.Seconds() * rateLimitRefill
		if bucket.tokens > rateLimitBurst {
			bucket.tokens = rateLimitBurst
		}
		bucket.last = now
	}
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}
