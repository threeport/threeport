package v0

import (
	"testing"
	"time"
)

// A zero or negative timeout waits the default, which is long enough for
// the first database migration on a dev tier cluster.
func TestAPIWaitTimeoutDefaultsWhenUnset(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		if got := apiWaitTimeout(timeout); got != DefaultAPIWaitTimeout {
			t.Errorf("apiWaitTimeout(%s) = %s, want %s", timeout, got, DefaultAPIWaitTimeout)
		}
	}
	if DefaultAPIWaitTimeout < 10*time.Minute {
		t.Errorf("DefaultAPIWaitTimeout = %s, shorter than a dev tier migration needs", DefaultAPIWaitTimeout)
	}
}

// A set timeout is kept.
func TestAPIWaitTimeoutKeepsASetValue(t *testing.T) {
	if got := apiWaitTimeout(20 * time.Minute); got != 20*time.Minute {
		t.Errorf("apiWaitTimeout(20m) = %s, want 20m", got)
	}
}

// The attempts cover the whole timeout, one request per interval plus the
// first, and a timeout shorter than one interval still makes one request.
func TestAPIWaitAttemptsCoverTheTimeout(t *testing.T) {
	cases := map[time.Duration]int{
		5 * time.Minute:  61,
		15 * time.Minute: 181,
		time.Second:      1,
	}
	for timeout, want := range cases {
		if got := apiWaitAttempts(timeout); got != want {
			t.Errorf("apiWaitAttempts(%s) = %d, want %d", timeout, got, want)
		}
	}
}

// waitForThreeportAPI returns once the API answers, without waiting out the
// timeout.
func TestWaitForThreeportAPIReturnsOnceTheAPIAnswers(t *testing.T) {
	calls := 0
	if err := waitForThreeportAPI(time.Hour, func() error {
		calls++
		return nil
	}); err != nil {
		t.Fatalf("waitForThreeportAPI: %v", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}
