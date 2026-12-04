package worker

import (
	"testing"
	"time"
)

func TestProbeWatch(t *testing.T) {
	t0 := time.Unix(1000, 0)
	const after = 30 * time.Second

	t.Run("consumer waiting since before the probe is stuck once stuckAfter passes", func(t *testing.T) {
		var p probeWatch
		p.fetchStarted(t0)
		p.probeWritten(t0.Add(time.Second))
		if p.overdue(t0.Add(30*time.Second), after) {
			t.Fatal("overdue before stuckAfter elapsed")
		}
		if !p.overdue(t0.Add(31*time.Second), after) {
			t.Fatal("not overdue after stuckAfter with nothing fetched")
		}
	})

	t.Run("any message fetched after the probe clears it", func(t *testing.T) {
		var p probeWatch
		p.fetchStarted(t0)
		p.probeWritten(t0)
		p.fetched(t0.Add(time.Second))
		p.fetchStarted(t0.Add(time.Second))
		if p.overdue(t0.Add(time.Hour), after) {
			t.Fatal("overdue although a message arrived")
		}
		if !p.needsProbe() {
			t.Fatal("a fetched message should allow the next probe")
		}
	})

	t.Run("fetch loop holding a message (adjudication paused) is not stuck", func(t *testing.T) {
		var p probeWatch
		p.fetchStarted(t0)
		p.fetched(t0) // got a message, now blocked handing it to Run
		p.probeWritten(t0.Add(time.Second))
		if p.overdue(t0.Add(time.Hour), after) {
			t.Fatal("overdue while the fetch loop holds a message")
		}
	})

	t.Run("no probe written (Kafka down) is never stuck", func(t *testing.T) {
		var p probeWatch
		p.fetchStarted(t0)
		if p.overdue(t0.Add(time.Hour), after) {
			t.Fatal("overdue without any accepted probe")
		}
	})

	t.Run("waiting that began after the probe was written is not stuck yet", func(t *testing.T) {
		var p probeWatch
		p.probeWritten(t0)
		p.fetchStarted(t0.Add(time.Second))
		if p.overdue(t0.Add(time.Hour), after) {
			t.Fatal("overdue although the wait began after the probe")
		}
	})

	t.Run("probe read back before the loop recorded writing it still counts", func(t *testing.T) {
		var p probeWatch
		p.fetchStarted(t0)
		p.fetched(t0.Add(100 * time.Millisecond)) // the probe, read back fast
		p.fetchStarted(t0.Add(100 * time.Millisecond))
		p.probeWritten(t0) // WriteMessages started at t0, returned after the read
		if !p.needsProbe() {
			t.Fatal("answered probe still pending: no further probes would be sent")
		}
		if p.overdue(t0.Add(time.Hour), after) {
			t.Fatal("overdue although the probe was read back")
		}
	})
}
