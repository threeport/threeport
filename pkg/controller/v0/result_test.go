package controller

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCompleteReportsAFinishedPass covers a handler that finished its pass.
// The pair carries no wait and no error.
func TestCompleteReportsAFinishedPass(t *testing.T) {
	delay, err := Complete()

	// check the pass is finished
	assert.Equal(t, int64(0), delay)
	assert.NoError(t, err)
}

// TestRequeueReportsAWait covers a handler that is waiting.
// The pair carries that delay and no error.
func TestRequeueReportsAWait(t *testing.T) {
	delay, err := Requeue(Requeue30s)

	// check the pass is waiting for the delay it named
	assert.Equal(t, Requeue30s, delay)
	assert.NoError(t, err)
}

// TestRetryReportsAFailure covers a handler that failed.
// The pair carries that error and no handler delay.
func TestRetryReportsAFailure(t *testing.T) {
	cause := errors.New("failed to get awsProvider")
	delay, err := Retry(cause)

	// check the pass failed with the error it named
	assert.Equal(t, int64(0), delay)
	assert.ErrorIs(t, err, cause)
}

// TestRetryRequiresAnError covers a retry built without an error.
// The pair still reports a failure.
func TestRetryRequiresAnError(t *testing.T) {
	_, err := Retry(nil)

	// check a missing error does not finish the pass
	require.EqualError(t, err, "reconcile retry requires an error")
}
