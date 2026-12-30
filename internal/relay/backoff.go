package relay

import (
	"math/rand/v2"
	"time"
)

const (
	defaultBackoffBase   = 2 * time.Second
	defaultBackoffMax    = 5 * time.Minute
	defaultBackoffJitter = 0.2
)

// computeBackoff calculates an exponential backoff delay with optional additive
// jitter, capped at max.
//
// Attempt numbering is 1-based (attempt=1 returns base plus optional jitter).
// Non-positive attempt, base, or max returns 0.
func computeBackoff(attempt int, base, max time.Duration, jitterFraction float64, randFloat func() float64) time.Duration {
	if attempt <= 0 || base <= 0 || max <= 0 {
		return 0
	}

	delay := base
	if delay >= max {
		delay = max
	} else {
		for i := 1; i < attempt; i++ {
			if delay >= max/2 {
				delay = max
				break
			}
			delay *= 2
		}
	}

	if jitterFraction > 0 && randFloat != nil && delay < max {
		r := randFloat()
		if !(r > 0) {
			r = 0
		} else if r > 1 {
			r = 1
		}
		jitter := float64(delay) * jitterFraction * r
		if jitter >= float64(max-delay) {
			return max
		}
		delay += time.Duration(jitter)
	}

	return delay
}

func defaultBackoff(attempt int) time.Duration {
	return computeBackoff(attempt, defaultBackoffBase, defaultBackoffMax, defaultBackoffJitter, rand.Float64)
}
