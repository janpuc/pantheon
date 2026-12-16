package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

type turnQueue struct {
	mu                      sync.Mutex
	limit, perAdapter, size int
	active                  int
	byAdapter               map[string]int
	waiting                 []*turnSlot
}

type turnSlot struct {
	adapter string
	ready   chan struct{}
	active  bool
}

func newTurnQueue(total, perAdapter, size int) *turnQueue {
	return &turnQueue{limit: total, perAdapter: perAdapter, size: size, byAdapter: make(map[string]int)}
}

func queueLimit(env string, fallback, min int) int {
	if n, err := strconv.Atoi(os.Getenv(env)); err == nil && n >= min {
		return n
	}
	return fallback
}

func (q *turnQueue) metrics(reg prometheus.Registerer) {
	reg.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "pantheon_sub_runner_queue_depth", Help: "Turns waiting for a model slot."}, func() float64 {
			q.mu.Lock()
			defer q.mu.Unlock()
			return float64(len(q.waiting))
		}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "pantheon_sub_runner_active_turns", Help: "Turns with a model slot."}, func() float64 {
			q.mu.Lock()
			defer q.mu.Unlock()
			return float64(q.active)
		}),
	)
}

func (q *turnQueue) admitRequest(w http.ResponseWriter, adapter string) (*turnSlot, bool) {
	slot, queued := q.admit(adapter)
	if slot == nil {
		w.Header().Set("Retry-After", "2")
		writeErr(w, http.StatusTooManyRequests, errors.New("Model queue is full. Try again shortly."))
	}
	return slot, queued
}

func (q *turnQueue) admit(adapter string) (slot *turnSlot, queued bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	slot = &turnSlot{adapter: adapter, ready: make(chan struct{})}
	q.admitEligible()
	if q.hasSlot(adapter) && !q.queuedFor(adapter) {
		q.start(slot)
		return slot, false
	}
	if len(q.waiting) >= q.size {
		return nil, false
	}
	q.waiting = append(q.waiting, slot)
	return slot, true
}

// queuedFor reports whether a waiter of the same adapter is already queued. The order
// inside one adapter stays first in first out.
func (q *turnQueue) queuedFor(adapter string) bool {
	for _, waiter := range q.waiting {
		if waiter.adapter == adapter {
			return true
		}
	}
	return false
}

func (q *turnQueue) hasSlot(adapter string) bool {
	return q.active < q.limit && q.byAdapter[adapter] < q.perAdapter
}

func (q *turnQueue) start(slot *turnSlot) {
	q.active++
	q.byAdapter[slot.adapter]++
	slot.active = true
	close(slot.ready)
}

func (q *turnQueue) release(slot *turnSlot) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if slot.active {
		q.active--
		q.byAdapter[slot.adapter]--
		slot.active = false
	} else if i := slices.Index(q.waiting, slot); i >= 0 {
		q.waiting = slices.Delete(q.waiting, i, i+1)
	}
	q.admitEligible()
}

// admitEligible starts the oldest eligible waiter. A waiter whose adapter has no free
// slot does not block the waiters of the other adapters.
func (q *turnQueue) admitEligible() {
	for {
		next := -1
		for i, waiter := range q.waiting {
			if q.hasSlot(waiter.adapter) {
				next = i
				break
			}
		}
		if next < 0 {
			return
		}
		q.start(q.waiting[next])
		q.waiting = slices.Delete(q.waiting, next, next+1)
	}
}

func (slot *turnSlot) wait(ctx context.Context) bool {
	select {
	case <-slot.ready:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
