// Package jobs runs long server actions (restarts, saves of settings)
// in the background so HTTP requests return immediately.
package jobs

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
)

// ErrBusy means another server job is already running.
var ErrBusy = errors.New("another server action is already running")

// Func does the work, reporting progress through the callback, and returns
// a final message.
type Func func(ctx context.Context, progress func(string)) (string, error)

// Active describes the job currently running.
type Active struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Job     string `json:"job"` // same as Kind; the Maintenance tab reads this name
	Message string `json:"message"`
	Started string `json:"started"`
}

// Runner runs at most one server job at a time.
type Runner struct {
	store   *store.Store
	mu      sync.Mutex
	active  *Active
	timeout time.Duration
}

// New returns a Runner that records jobs in st.
func New(st *store.Store) *Runner {
	return &Runner{store: st, timeout: 30 * time.Minute}
}

// Current returns the running job, or nil.
func (r *Runner) Current() *Active {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		return nil
	}
	a := *r.active
	return &a
}

// Start launches fn in the background and returns its job id.
func (r *Runner) Start(kind, username, first string, fn Func) (int64, error) {
	r.mu.Lock()
	if r.active != nil {
		r.mu.Unlock()
		return 0, ErrBusy
	}
	id, err := r.store.CreateJob(context.Background(), kind, username, first)
	if err != nil {
		r.mu.Unlock()
		return 0, err
	}
	r.active = &Active{ID: id, Kind: kind, Job: kind, Message: first, Started: time.Now().Format("2006-01-02 15:04")}
	r.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
		defer cancel()
		progress := func(msg string) {
			r.mu.Lock()
			if r.active != nil {
				r.active.Message = msg
			}
			r.mu.Unlock()
			if err := r.store.UpdateJob(context.Background(), id, "running", msg); err != nil {
				log.Printf("job %d progress: %v", id, err)
			}
		}
		msg, err := fn(ctx, progress)
		status := "ok"
		if err != nil {
			status, msg = "failed", err.Error()
		}
		if err := r.store.UpdateJob(context.Background(), id, status, msg); err != nil {
			log.Printf("job %d finish: %v", id, err)
		}
		log.Printf("job %d %s %s: %s", id, kind, status, msg)
		r.mu.Lock()
		r.active = nil
		r.mu.Unlock()
	}()
	return id, nil
}
