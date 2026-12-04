package worker

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

// ErrConsumerStuck is what Run returns when the Kafka consumer stopped
// receiving messages while Kafka itself kept accepting them.
var ErrConsumerStuck = errors.New("kafka consumer stuck: probes are accepted by Kafka but nothing comes back")

// The consumer-group reader can end up never being handed its partitions
// (seen on a freshly installed, slower machine: Kafka's brokers come up one
// by one while bid-worker is already joining the group). Every bid then sits
// in Kafka unread: no price update, no error for the bidder, no bids row, and
// items never close because their close marker is never read either. Nothing
// crashes, so nothing restarts it.
//
// probeWatch notices that state end to end. Every probe interval the worker
// writes a probe message to its own topic. If Kafka accepted a probe but the
// worker has been waiting for its next message since before that probe was
// written, for longer than stuckAfter, and Kafka still accepts a fresh probe
// now, then the consumer is stuck and Run exits so the pod is restarted.
//
// What it deliberately does not count as stuck:
//   - Kafka down (TC-10, TC-16): publishing fails, so no probe is pending.
//   - Postgres or Redis down (TC-11, TC-12): adjudication may pause, but the
//     fetch loop is then holding a message, not waiting for one.
//   - A backlog (TC-03): messages keep arriving, each one resets the wait.
//
// A probe counts as answered by any message fetched at or after the moment it
// was written - compared by time, because the worker can read a probe back
// before the probe loop has even recorded writing it.
type probeWatch struct {
	mu          sync.Mutex
	waitingFrom time.Time // when the fetch loop started waiting for its next message; zero while it holds one
	lastFetch   time.Time // when Kafka last handed the fetch loop a message
	pendingFrom time.Time // when the newest accepted probe was written; zero if none yet
}

// fetchStarted is called by the fetch loop before it asks Kafka for a message.
func (p *probeWatch) fetchStarted(now time.Time) {
	p.mu.Lock()
	if p.waitingFrom.IsZero() {
		p.waitingFrom = now
	}
	p.mu.Unlock()
}

// fetched is called when Kafka handed the fetch loop a message.
func (p *probeWatch) fetched(now time.Time) {
	p.mu.Lock()
	p.waitingFrom = time.Time{}
	p.lastFetch = now
	p.mu.Unlock()
}

func (p *probeWatch) pending() bool {
	return !p.pendingFrom.IsZero() && p.lastFetch.Before(p.pendingFrom)
}

// needsProbe reports whether a new probe should be written (none is pending).
func (p *probeWatch) needsProbe() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.pending()
}

// probeWritten records a probe Kafka accepted, written starting at sentAt.
func (p *probeWatch) probeWritten(sentAt time.Time) {
	p.mu.Lock()
	p.pendingFrom = sentAt
	p.mu.Unlock()
}

// overdue reports whether the pending probe has gone unanswered past
// stuckAfter while the fetch loop has been waiting since before it was written.
func (p *probeWatch) overdue(now time.Time, stuckAfter time.Duration) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pending() && !p.waitingFrom.IsZero() &&
		!p.waitingFrom.After(p.pendingFrom) && now.Sub(p.pendingFrom) >= stuckAfter
}

// probeLoop writes probes and reports a stuck consumer by calling stuck once.
func (w *Worker) probeLoop(ctx context.Context, stuck func()) {
	if w.cfg.ProbeInterval <= 0 {
		return
	}
	ticker := time.NewTicker(w.cfg.ProbeInterval)
	defer ticker.Stop()
	publish := func() bool {
		pctx, cancel := context.WithTimeout(ctx, w.cfg.ProbeInterval)
		defer cancel()
		return w.producer.PublishProbe(pctx) == nil
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now := time.Now()
		if w.probe.needsProbe() {
			if publish() {
				w.probe.probeWritten(now)
			}
			continue
		}
		// Only a Kafka that accepts writes right now proves the consumer is
		// the problem; while Kafka is down, waiting is the right thing to do.
		if w.probe.overdue(now, w.cfg.StuckAfter) && publish() && w.probe.overdue(time.Now(), w.cfg.StuckAfter) {
			log.Printf("worker: no message from Kafka for %s although Kafka accepts writes - consumer is stuck, exiting so it is restarted", w.cfg.StuckAfter)
			stuck()
			return
		}
	}
}
