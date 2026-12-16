package v0

import (
	"errors"
	"testing"
	"time"
)

// fakeAPIWaitClock replaces the wait's clock with one that moves only when
// the wait sleeps or a request takes time.
type fakeAPIWaitClock struct {
	now    time.Time
	sleeps []time.Duration
}

// useFakeAPIWaitClock installs a fake clock for the length of a test.
func useFakeAPIWaitClock(t *testing.T) *fakeAPIWaitClock {
	t.Helper()
	clock := &fakeAPIWaitClock{now: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)}
	previousNow, previousSleep := apiWaitNow, apiWaitSleep
	apiWaitNow = func() time.Time { return clock.now }
	apiWaitSleep = func(d time.Duration) {
		clock.sleeps = append(clock.sleeps, d)
		clock.now = clock.now.Add(d)
	}
	t.Cleanup(func() { apiWaitNow, apiWaitSleep = previousNow, previousSleep })

	return clock
}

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

// The wait returns once the API answers, without waiting out the timeout.
func TestWaitForThreeportAPIReturnsOnceTheAPIAnswers(t *testing.T) {
	clock := useFakeAPIWaitClock(t)
	calls := 0
	if err := waitForThreeportAPI(time.Hour, func() error {
		calls++
		if calls < 3 {
			return errors.New("connection refused")
		}
		return nil
	}); err != nil {
		t.Fatalf("waitForThreeportAPI: %v", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3", calls)
	}
	if len(clock.sleeps) != 2 {
		t.Errorf("sleeps = %v, want two pauses", clock.sleeps)
	}
}

// Requests that hang until their client times out count against the
// timeout, so the wait ends near the timeout and not after it many times
// over.
func TestTheAPIWaitTimeoutCountsSlowRequests(t *testing.T) {
	clock := useFakeAPIWaitClock(t)
	start := clock.now
	requestTime := 10 * time.Second
	calls := 0
	err := waitForThreeportAPI(time.Minute, func() error {
		calls++
		clock.now = clock.now.Add(requestTime)
		return errors.New("context deadline exceeded")
	})
	if err == nil {
		t.Fatal("waitForThreeportAPI returned no error for an API that never answers")
	}

	// the wait may overrun only by the request that crossed the deadline
	if elapsed := clock.now.Sub(start); elapsed > time.Minute+requestTime {
		t.Errorf("waited %s for a 1m timeout", elapsed)
	}

	// 10s requests with 5s pauses fit four times in a minute, then one more
	// request starts before the deadline
	if calls != 5 {
		t.Errorf("calls = %d, want 5", calls)
	}
}

// The last pause is cut short at the deadline, so a timeout shorter than an
// interval makes one more request at the deadline and stops.
func TestTheAPIWaitNeverPausesPastTheDeadline(t *testing.T) {
	clock := useFakeAPIWaitClock(t)
	calls := 0
	err := waitForThreeportAPI(2*time.Second, func() error {
		calls++
		return errors.New("connection refused")
	})
	if err == nil {
		t.Fatal("waitForThreeportAPI returned no error for an API that never answers")
	}
	if len(clock.sleeps) != 1 || clock.sleeps[0] != 2*time.Second {
		t.Errorf("sleeps = %v, want one pause of 2s", clock.sleeps)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}
