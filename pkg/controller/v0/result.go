package controller

import "errors"

// Complete reports that this reconcile pass is finished.
// The wrapper marks the object reconciled.
func Complete() (int64, error) {
	return 0, nil
}

// Requeue reports that this pass is waiting.
// The wrapper waits delay seconds and tries again.
func Requeue(delay int64) (int64, error) {
	return delay, nil
}

// Retry reports that this pass failed.
// The wrapper records the error and retries with its own backoff.
func Retry(err error) (int64, error) {
	// a missing error is still a failed pass
	if err == nil {
		err = errors.New("reconcile retry requires an error")
	}
	return 0, err
}
