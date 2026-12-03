package controller

import "errors"

// Result is the outcome of one reconcile pass.
// A handler returns Complete, Requeue, or Retry.
type Result interface {
	// Kind reports which outcome this is.
	Kind() ResultKind
	// Delay reports how many seconds a waiting pass asks for.
	Delay() int64
	// Err reports the failure a retry carries.
	Err() error
	isResult()
}

// ResultKind is which outcome a reconcile pass returned.
type ResultKind int

const (
	// KindComplete means the pass is finished.
	KindComplete ResultKind = iota
	// KindRequeue means the pass is waiting.
	KindRequeue
	// KindRetry means the pass failed.
	KindRetry
)

type completeResult struct{}

type requeueResult struct {
	delay int64
}

type retryResult struct {
	err error
}

// Complete reports that this reconcile pass is finished.
// The wrapper marks the object reconciled.
func Complete() Result {
	return completeResult{}
}

// Requeue reports that this pass is waiting.
// The wrapper waits delay seconds and tries again.
func Requeue(delay int64) Result {
	return requeueResult{delay: delay}
}

// Retry reports that this pass failed.
// The wrapper records the error and retries with its own backoff.
func Retry(err error) Result {
	// a missing error is still a failed pass
	if err == nil {
		err = errors.New("reconcile retry requires an error")
	}
	return retryResult{err: err}
}

// Kind reports a finished pass.
func (completeResult) Kind() ResultKind { return KindComplete }

// Delay reports no wait for a finished pass.
func (completeResult) Delay() int64 { return 0 }

// Err reports no failure for a finished pass.
func (completeResult) Err() error { return nil }

// isResult keeps Result implementations in this package.
func (completeResult) isResult() {}

// Kind reports a waiting pass.
func (r requeueResult) Kind() ResultKind { return KindRequeue }

// Delay reports how many seconds this pass waits.
func (r requeueResult) Delay() int64 { return r.delay }

// Err reports no failure for a waiting pass.
func (requeueResult) Err() error { return nil }

// isResult keeps Result implementations in this package.
func (requeueResult) isResult() {}

// Kind reports a failed pass.
func (retryResult) Kind() ResultKind { return KindRetry }

// Delay reports no handler wait for a failed pass.
func (retryResult) Delay() int64 { return 0 }

// Err reports the failure this pass carries.
func (r retryResult) Err() error { return r.err }

// isResult keeps Result implementations in this package.
func (retryResult) isResult() {}
