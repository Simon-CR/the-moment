package main

// Transient storage for jobs waiting on a spool decision.
//
// This is deliberately NOT a G-code repository. The Moment processes a file and
// lets go of it; a hold is a short-lived decision point, not storage. So held
// jobs live in memory only, expire on a timer, and are gone after a restart —
// which is the honest behaviour, because a job the user has forgotten about
// should not silently print days later.
//
// The hold only exists for problems the user can actually fix on the spot: no
// spool assigned, not enough left, wrong material. Anything else is rejected
// outright and never reaches here.

import (
	"sync"
	"time"
)

// heldJob is a submitted job parked for a decision.
type heldJob struct {
	ID        string
	PrinterID string
	Job       *GatewayJob
	Problems  []GatewayProblem
	HeldAt    time.Time
	ExpiresAt time.Time
}

// heldJobStore keeps held jobs until they are released, cancelled or expire.
type heldJobStore struct {
	mu   sync.Mutex
	jobs map[string]*heldJob
	ttl  time.Duration
}

func newHeldJobStore(ttl time.Duration) *heldJobStore {
	if ttl <= 0 {
		ttl = DefaultGatewayHoldTTLMinutes * time.Minute
	}
	return &heldJobStore{
		jobs: make(map[string]*heldJob),
		ttl:  ttl,
	}
}

// put parks a job and returns its ID.
//
// Expiry is checked lazily on access rather than by a background timer. A held
// job is only interesting when someone looks for it, and a sweeper goroutine
// would be one more thing to shut down cleanly for no benefit.
func (s *heldJobStore) put(id, printerID string, job *GatewayJob, problems []GatewayProblem) *heldJob {
	if s == nil {
		return nil
	}
	now := time.Now()
	entry := &heldJob{
		ID:        id,
		PrinterID: printerID,
		Job:       job,
		Problems:  problems,
		HeldAt:    now,
		ExpiresAt: now.Add(s.ttl),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireLocked(now)
	s.jobs[id] = entry
	return entry
}

// take removes and returns a job, or nil if it is unknown or expired. Removal
// is unconditional: a job is acted on once, and a second click must not send a
// second copy to the printer.
func (s *heldJobStore) take(id string) *heldJob {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	s.expireLocked(now)

	entry, ok := s.jobs[id]
	if !ok {
		return nil
	}
	delete(s.jobs, id)
	return entry
}

// list returns the live held jobs, newest first, for display in The Moment.
// The G-code content is deliberately left in place rather than copied; callers
// must not mutate it.
func (s *heldJobStore) list() []*heldJob {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireLocked(time.Now())

	out := make([]*heldJob, 0, len(s.jobs))
	for _, entry := range s.jobs {
		out = append(out, entry)
	}
	// Newest first: a user who just sent something expects to see it at the top.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].HeldAt.After(out[i].HeldAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// clear drops everything, used on shutdown so a held job never outlives the
// process that was holding it.
func (s *heldJobStore) clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = make(map[string]*heldJob)
}

// expireLocked removes timed-out entries. Callers must hold the mutex.
func (s *heldJobStore) expireLocked(now time.Time) {
	for id, entry := range s.jobs {
		if now.After(entry.ExpiresAt) {
			delete(s.jobs, id)
		}
	}
}
