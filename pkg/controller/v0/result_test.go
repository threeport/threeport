package controller

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCompleteReportsAFinishedPass covers a handler that finished its pass.
// The result carries no wait and no error.
func TestCompleteReportsAFinishedPass(t *testing.T) {
	result := Complete()

	// check the pass is finished
	assert.Equal(t, KindComplete, result.Kind())
	assert.Equal(t, int64(0), result.Delay())
	assert.NoError(t, result.Err())
}

// TestRequeueReportsAWait covers a handler that is waiting.
// The result carries that delay and no error.
func TestRequeueReportsAWait(t *testing.T) {
	result := Requeue(Requeue30s)

	// check the pass is waiting for the delay it named
	assert.Equal(t, KindRequeue, result.Kind())
	assert.Equal(t, Requeue30s, result.Delay())
	assert.NoError(t, result.Err())
}

// TestRetryReportsAFailure covers a handler that failed.
// The result carries that error and no handler delay.
func TestRetryReportsAFailure(t *testing.T) {
	cause := errors.New("failed to get awsProvider")
	result := Retry(cause)

	// check the pass failed with the error it named
	assert.Equal(t, KindRetry, result.Kind())
	assert.Equal(t, int64(0), result.Delay())
	assert.ErrorIs(t, result.Err(), cause)
}

// TestRetryRequiresAnError covers a retry built without an error.
// The result still reports a failure.
func TestRetryRequiresAnError(t *testing.T) {
	result := Retry(nil)

	// check a missing error does not finish the pass
	require.Equal(t, KindRetry, result.Kind())
	assert.EqualError(t, result.Err(), "reconcile retry requires an error")
}
