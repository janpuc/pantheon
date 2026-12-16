package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestTurnQueuePreservesFIFOCapsAndRejectsFullRequests(t *testing.T) {
	q := newTurnQueue(3, 2, 2)
	first, _ := q.admit("first-adapter")
	second, _ := q.admit("first-adapter")
	third, queued := q.admit("second-adapter")
	if queued || !third.active {
		t.Fatal("expected second adapter to use the third slot")
	}
	fourth, queued := q.admit("first-adapter")
	if !queued || fourth.active {
		t.Fatal("expected first adapter to queue")
	}
	fifth, queued := q.admit("second-adapter")
	if !queued || fifth.active {
		t.Fatal("expected total limit to queue second adapter")
	}
	w := httptest.NewRecorder()
	if slot, _ := q.admitRequest(w, "first-adapter"); slot != nil || w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("bad full response: status=%d headers=%v body=%s", w.Code, w.Header(), w.Body)
	}
	q.release(third)
	if !fifth.active {
		t.Fatal("the free slot did not reach the eligible waiter")
	}
	if fourth.active {
		t.Fatal("the saturated adapter skipped its own queue")
	}
	q.release(second)
	if !fourth.active {
		t.Fatal("FIFO waiters were not admitted on release")
	}
	q.release(first)
	q.release(fourth)
	q.release(fifth)
	if q.active != 0 {
		t.Fatalf("leaked %d slots", q.active)
	}
}

func TestTurnQueueCancelledWaiterAndMetrics(t *testing.T) {
	q := newTurnQueue(1, 1, 2)
	r := prometheus.NewRegistry()
	q.metrics(r)
	running, _ := q.admit("first")
	queued, _ := q.admit("first")
	m, err := r.Gather()
	if err != nil || len(m) != 2 || m[0].Metric[0].GetGauge().GetValue() != 1 || m[1].Metric[0].GetGauge().GetValue() != 1 {
		t.Fatalf("queue metrics: %+v %v", m, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if queued.wait(ctx) {
		t.Fatal("cancelled waiter is still active")
	}
	q.release(queued)
	q.release(running)
	if q.active != 0 || len(q.waiting) != 0 {
		t.Fatal("cancelled waiter leaked")
	}
}

func TestTurnQueueAdmitsTheOldestEligibleWaiter(t *testing.T) {
	q := newTurnQueue(3, 2, 4)
	firstA, _ := q.admit("a")
	secondA, _ := q.admit("a")
	queuedA, queued := q.admit("a")
	if !queued || queuedA.active {
		t.Fatal("expected the third request of the saturated adapter to queue")
	}
	firstB, queued := q.admit("b")
	if queued || !firstB.active {
		t.Fatal("the free global slot did not reach the other adapter")
	}
	laterA, queued := q.admit("a")
	if !queued || laterA.active {
		t.Fatal("expected the later request of the saturated adapter to queue")
	}
	q.release(firstA)
	if !queuedA.active || laterA.active {
		t.Fatal("the order inside one adapter was not kept")
	}
	q.release(secondA)
	if !laterA.active {
		t.Fatal("the queued request of the adapter was not admitted")
	}
	q.release(queuedA)
	q.release(laterA)
	q.release(firstB)
	if q.active != 0 || len(q.waiting) != 0 {
		t.Fatalf("leaked %d slots and %d waiters", q.active, len(q.waiting))
	}
}
