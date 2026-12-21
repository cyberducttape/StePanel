package stepanel

// The durable job worker loop: claiming, running handlers, lease renewal,
// and backoff after control-plane database failures.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// RunWorker consumes the durable queue until ctx is cancelled. It is kept
// independent of HTTP and platform helpers so it can run in the panel process
// during the single-host phase or in a separately supervised worker later.
func (j *Jobs) RunWorker(ctx context.Context, owner string, kinds []string, poll time.Duration, handler DurableJobHandler) error {
	if j.db == nil || strings.TrimSpace(owner) == "" || handler == nil {
		return errors.New("durable worker requires a database, owner, and handler")
	}
	if j.requireCompatibleWorker.Load() {
		if err := j.verifyWorkerContract(); err != nil {
			return fmt.Errorf("refusing incompatible durable worker startup: %w", err)
		}
	}
	if poll <= 0 {
		poll = time.Second
	}
	backoff := workerBackoff{base: poll}
	// Startup database steps retry like the loop's: the panel's embedded
	// worker is never restarted, so it must not give up on a momentary lock.
	for {
		if _, err := j.RequeueExpired(); err == nil {
			break
		} else if !j.workerTransientFailure(ctx, owner, "requeue expired jobs at startup", err, &backoff) {
			return ctx.Err()
		}
	}
	startedAt := time.Now().UTC()
	heartbeat := &workerHeartbeatState{currentJobs: make(map[string]bool)}
	currentJobs := func() []string {
		heartbeat.mu.RLock()
		defer heartbeat.mu.RUnlock()
		result := make([]string, 0, len(heartbeat.currentJobs))
		for jobID := range heartbeat.currentJobs {
			result = append(result, jobID)
		}
		sort.Strings(result)
		return result
	}
	hostID := workerHostID()
	for {
		if err := j.publishWorkerHeartbeat(owner, hostID, os.Getpid(), startedAt, kinds, currentJobs()); err == nil {
			break
		} else if !j.workerTransientFailure(ctx, owner, "publish its heartbeat at startup", err, &backoff) {
			return ctx.Err()
		}
	}
	heartbeatStop := make(chan struct{})
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(workerHeartbeatFreshness / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := j.publishWorkerHeartbeat(owner, hostID, os.Getpid(), startedAt, kinds, currentJobs()); err != nil {
					log.Printf("publish worker heartbeat %s: %v", owner, err)
				}
			case <-heartbeatStop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		close(heartbeatStop)
		<-heartbeatDone
		if err := j.removeWorkerHeartbeat(owner); err != nil {
			log.Printf("remove worker heartbeat %s: %v", owner, err)
		}
	}()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	requeueTicker := time.NewTicker(j.leaseDuration() / 3)
	defer requeueTicker.Stop()
	paused := false
	for {
		if j.requireCompatibleWorker.Load() {
			if err := j.verifyWorkerContract(); err != nil {
				return fmt.Errorf("worker contract changed; refusing further job claims: %w", err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-requeueTicker.C:
			if _, err := j.RequeueExpired(); err != nil {
				if !j.workerTransientFailure(ctx, owner, "requeue expired jobs", err, &backoff) {
					return ctx.Err()
				}
				continue
			}
			j.mu.Lock()
			j.pruneFinishedCacheLocked(time.Now().Add(-finishedCacheRetention))
			j.mu.Unlock()
		default:
		}
		if open, reason := j.claimsOpen(); !open {
			if !paused {
				log.Printf("worker %s paused before claiming jobs: %s", owner, reason)
				paused = true
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
			continue
		} else if paused {
			log.Printf("worker %s resumed claiming jobs", owner)
			paused = false
		}
		item, claimed, err := j.ClaimNext(owner, kinds...)
		if err != nil {
			if !j.workerTransientFailure(ctx, owner, "claim a job", err, &backoff) {
				return ctx.Err()
			}
			continue
		}
		j.workerRecovered(owner, &backoff)
		if claimed {
			heartbeat.mu.Lock()
			heartbeat.currentJobs[item.ID] = true
			heartbeat.mu.Unlock()
			cancelRequested, cancelErr := j.CancellationRequestedWithError(item.ID)
			if cancelErr != nil {
				heartbeat.mu.Lock()
				delete(heartbeat.currentJobs, item.ID)
				heartbeat.mu.Unlock()
				// The claim's lease expires and the job is requeued.
				if !j.workerTransientFailure(ctx, owner, "verify cancellation state for job "+item.ID, cancelErr, &backoff) {
					return ctx.Err()
				}
				continue
			}
			if cancelRequested {
				if err := j.finishClaim(item.ID, item.LeaseToken, func(job *Job) {
					job.State = "cancelled"
					now := time.Now().UTC()
					job.FinishedAt = &now
				}); err != nil {
					if errors.Is(err, errJobLeaseNotHeld) {
						heartbeat.mu.Lock()
						delete(heartbeat.currentJobs, item.ID)
						heartbeat.mu.Unlock()
						continue
					}
					heartbeat.mu.Lock()
					delete(heartbeat.currentJobs, item.ID)
					heartbeat.mu.Unlock()
					if !j.workerTransientFailure(ctx, owner, "cancel job "+item.ID, err, &backoff) {
						return ctx.Err()
					}
					continue
				}
				heartbeat.mu.Lock()
				delete(heartbeat.currentJobs, item.ID)
				heartbeat.mu.Unlock()
				continue
			}
			var output []byte
			output, err = func() (runOutput []byte, runErr error) {
				handlerCtx, stopLease := j.maintainLeaseContext(ctx, &item)
				defer stopLease()
				defer func() {
					if recovered := recover(); recovered != nil {
						runErr = fmt.Errorf("worker panic: %v\n%s", recovered, debug.Stack())
					}
				}()
				return handler(handlerCtx, item)
			}()
			if err != nil {
				if failErr := j.failClaimWithOutput(item.ID, item.LeaseToken, err.Error(), !isNonRetryableJobError(err), output); failErr != nil {
					heartbeat.mu.Lock()
					delete(heartbeat.currentJobs, item.ID)
					heartbeat.mu.Unlock()
					if errors.Is(failErr, errJobLeaseNotHeld) {
						// A replacement worker owns the claim now. It is responsible
						// for completing or retrying the durable operation.
						continue
					}
					// The claim's lease expires and the job is retried.
					if !j.workerTransientFailure(ctx, owner, "record failure of job "+item.ID, failErr, &backoff) {
						return ctx.Err()
					}
					continue
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
			} else if err := j.finishClaim(item.ID, item.LeaseToken, func(job *Job) {
				job.State = "completed"
				job.Progress = 100
				job.Output = append([]byte(nil), output...)
				now := time.Now().UTC()
				job.FinishedAt = &now
			}); err != nil {
				heartbeat.mu.Lock()
				delete(heartbeat.currentJobs, item.ID)
				heartbeat.mu.Unlock()
				if errors.Is(err, errJobLeaseNotHeld) {
					continue
				}
				// The claim's lease expires and the job is retried.
				if !j.workerTransientFailure(ctx, owner, "record completion of job "+item.ID, err, &backoff) {
					return ctx.Err()
				}
				continue
			}
			heartbeat.mu.Lock()
			delete(heartbeat.currentJobs, item.ID)
			heartbeat.mu.Unlock()
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case <-requeueTicker.C:
			// The loop's top-level select handles lease recovery while work is
			// being claimed or completed. When the queue is idle, this select is
			// the only place that can observe the recovery ticker; omitting it
			// leaves abandoned jobs in running forever after their leases expire.
			if _, err := j.RequeueExpired(); err != nil {
				if !j.workerTransientFailure(ctx, owner, "requeue expired jobs", err, &backoff) {
					return ctx.Err()
				}
				continue
			}
			j.mu.Lock()
			j.pruneFinishedCacheLocked(time.Now().Add(-finishedCacheRetention))
			j.mu.Unlock()
		}
	}
}

// workerBackoff spaces retries of a worker step that failed with a
// control-plane database error.
type workerBackoff struct {
	base     time.Duration
	delay    time.Duration
	failures int
	// recorded is the error the worker last reported for readiness.
	recorded error
}

const maxWorkerBackoff = 30 * time.Second

func (b *workerBackoff) next() time.Duration {
	if b.delay <= 0 {
		b.delay = b.base
	} else if b.delay *= 2; b.delay > maxWorkerBackoff {
		b.delay = maxWorkerBackoff
	}
	b.failures++
	return b.delay
}

func (b *workerBackoff) reset() {
	b.delay, b.failures = 0, 0
}

// workerRecovered clears the readiness error a worker reported once its
// loop works again, unless a different failure has replaced it since.
func (j *Jobs) workerRecovered(owner string, backoff *workerBackoff) {
	if backoff.failures == 0 {
		return
	}
	log.Printf("worker %s recovered after %d failed attempts", owner, backoff.failures)
	j.mu.Lock()
	if backoff.recorded != nil && j.persistErr != nil && errors.Is(j.persistErr, backoff.recorded) {
		j.persistErr = nil
	}
	j.mu.Unlock()
	backoff.recorded = nil
	backoff.reset()
}

// workerTransientFailure handles a database error inside the worker loop.
// Such errors are transient (a lock race with another process, a brief
// outage): the worker logs, records the failure for readiness, waits with
// backoff, and keeps running. Exiting instead would kill the worker process
// (or silently stop the panel's embedded worker for good) and cancel the
// jobs its sibling consumers are running. A claim whose bookkeeping failed
// is not lost: its lease expires and the job is requeued. It reports false
// only when ctx ended.
func (j *Jobs) workerTransientFailure(ctx context.Context, owner, step string, err error, backoff *workerBackoff) bool {
	delay := backoff.next()
	if backoff.failures == 1 || backoff.failures%20 == 0 {
		log.Printf("worker %s could not %s (attempt %d, retrying in %s): %v", owner, step, backoff.failures, delay, err)
	}
	j.mu.Lock()
	// A fixed operation name: the step can name a job and must not become
	// an unbounded metrics or log label.
	j.observePersistFailureLocked("durable_worker_loop", err)
	backoff.recorded = j.persistErr
	j.mu.Unlock()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// RunWorkerPool runs the durable worker with the configured number of local
// consumers. Each consumer has its own lease owner and heartbeat, while
// ClaimNext provides the cross-process atomic queue admission.
func (j *Jobs) RunWorkerPool(ctx context.Context, owner string, kinds []string, poll time.Duration, concurrency int, handler DurableJobHandler) error {
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency == 1 {
		return j.RunWorker(ctx, owner, kinds, poll, handler)
	}
	poolCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, concurrency)
	var workers sync.WaitGroup
	for index := 0; index < concurrency; index++ {
		workerOwner := fmt.Sprintf("%s-%d", owner, index)
		workers.Add(1)
		go func() {
			defer workers.Done()
			err := j.RunWorker(poolCtx, workerOwner, kinds, poll, handler)
			if err != nil && !errors.Is(err, context.Canceled) {
				cancel()
			}
			errs <- err
		}()
	}
	workers.Wait()
	close(errs)
	if err := ctx.Err(); err != nil {
		return err
	}
	for err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	return context.Canceled
}

// maintainLease keeps a local long-running execution owned until its callback
// finishes. A worker that loses the lease is logged and must not silently
// assume another worker will preserve its side effects.
func (j *Jobs) maintainLease(item *Job) func() {
	if j.db == nil || item == nil || item.LeaseToken == "" {
		return func() {}
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	interval := j.leaseDuration() / 3
	go func(owner, id string) {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				ok, err := j.Renew(id, owner)
				if err != nil {
					log.Printf("renew job lease %s: %v", id, err)
				} else if !ok {
					log.Printf("job lease %s is no longer owned by local worker", id)
					return
				}
			case <-stop:
				return
			}
		}
	}(item.LeaseToken, item.ID)
	return func() {
		close(stop)
		<-done
	}
}

// maintainLeaseContext renews a durable worker lease and cancels the handler
// context as soon as renewal fails or ownership is lost. Continuing a handler
// after that boundary could let two workers perform the same side effect.
func (j *Jobs) maintainLeaseContext(parent context.Context, item *Job) (context.Context, func()) {
	if j.db == nil || item == nil || item.LeaseToken == "" {
		return parent, func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	stop := make(chan struct{})
	done := make(chan struct{})
	interval := j.leaseDuration() / 3
	go func(owner, id string) {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				ok, err := j.Renew(id, owner)
				if err != nil {
					log.Printf("renew job lease %s: %v", id, err)
					cancel()
					return
				}
				if !ok {
					log.Printf("job lease %s is no longer owned by local worker", id)
					cancel()
					return
				}
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}(item.LeaseToken, item.ID)
	return ctx, func() {
		close(stop)
		<-done
		cancel()
	}
}
