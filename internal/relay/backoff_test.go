package relay

import (
	"testing"
	"time"
)

func TestComputeBackoff_ExponentialProgressionWithoutJitter(t *testing.T) {
	want := []time.Duration{
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		32 * time.Second,
		64 * time.Second,
		128 * time.Second,
		256 * time.Second,
		300 * time.Second,
		300 * time.Second,
	}

	for i, wantDelay := range want {
		attempt := i + 1
		got := computeBackoff(attempt, defaultBackoffBase, defaultBackoffMax, 0, nil)
		if got != wantDelay {
			t.Errorf("computeBackoff(attempt=%d, no jitter) = %v, want %v", attempt, got, wantDelay)
		}
	}
}

func TestComputeBackoff_AdditiveJitterAndCap(t *testing.T) {
	constFloat := func(v float64) func() float64 {
		return func() float64 { return v }
	}

	tests := []struct {
		name      string
		attempt   int
		randVal   float64
		wantDelay time.Duration
	}{
		{
			name:      "rand 0.0 adds no jitter",
			attempt:   3, // 8s
			randVal:   0.0,
			wantDelay: 8 * time.Second,
		},
		{
			name:      "rand 0.5 adds 10 percent jitter",
			attempt:   3, // 8s + 0.8s
			randVal:   0.5,
			wantDelay: 8800 * time.Millisecond,
		},
		{
			name:      "rand 1.0 adds 20 percent jitter",
			attempt:   3, // 8s + 1.6s
			randVal:   1.0,
			wantDelay: 9600 * time.Millisecond,
		},
		{
			name:      "rand below 0 clamped to 0",
			attempt:   3,
			randVal:   -0.5,
			wantDelay: 8 * time.Second,
		},
		{
			name:      "rand above 1 clamped to 1",
			attempt:   3,
			randVal:   1.5,
			wantDelay: 9600 * time.Millisecond,
		},
		{
			name:      "jitter capped at max (256s + 20% = 307.2s -> 300s)",
			attempt:   8, // 256s
			randVal:   1.0,
			wantDelay: defaultBackoffMax,
		},
		{
			name:      "delay already at max stays capped with jitter",
			attempt:   9, // 300s
			randVal:   1.0,
			wantDelay: defaultBackoffMax,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := computeBackoff(tc.attempt, defaultBackoffBase, defaultBackoffMax, defaultBackoffJitter, constFloat(tc.randVal))
			if got != tc.wantDelay {
				t.Errorf("computeBackoff(attempt=%d, rand=%v) = %v, want %v", tc.attempt, tc.randVal, got, tc.wantDelay)
			}
		})
	}
}

func TestComputeBackoff_EdgeCasesAndOverflowSafety(t *testing.T) {
	if got := computeBackoff(0, defaultBackoffBase, defaultBackoffMax, defaultBackoffJitter, func() float64 { return 0.5 }); got != 0 {
		t.Errorf("attempt=0: got %v, want 0", got)
	}
	if got := computeBackoff(-5, defaultBackoffBase, defaultBackoffMax, defaultBackoffJitter, func() float64 { return 0.5 }); got != 0 {
		t.Errorf("attempt=-5: got %v, want 0", got)
	}
	if got := computeBackoff(1, 0, defaultBackoffMax, defaultBackoffJitter, func() float64 { return 0.5 }); got != 0 {
		t.Errorf("base=0: got %v, want 0", got)
	}
	if got := computeBackoff(1, defaultBackoffBase, 0, defaultBackoffJitter, func() float64 { return 0.5 }); got != 0 {
		t.Errorf("max=0: got %v, want 0", got)
	}
	if got := computeBackoff(1, 10*time.Minute, defaultBackoffMax, defaultBackoffJitter, func() float64 { return 1.0 }); got != defaultBackoffMax {
		t.Errorf("base>=max: got %v, want %v", got, defaultBackoffMax)
	}

	got := computeBackoff(1000, defaultBackoffBase, defaultBackoffMax, defaultBackoffJitter, func() float64 { return 1.0 })
	if got != defaultBackoffMax {
		t.Errorf("attempt=1000: got %v, want %v", got, defaultBackoffMax)
	}
	if got <= 0 {
		t.Errorf("attempt=1000 produced non-positive duration: %v", got)
	}
}
