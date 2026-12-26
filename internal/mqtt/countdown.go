// SPDX-License-Identifier: GPL-3.0-only

package mqtt

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/airfryer"
)

// deviceTelemetry serializes reported state and estimated countdown publications.
// The adapter worker remains the sole owner of actual appliance I/O.
type deviceTelemetry struct {
	mu                 sync.Mutex
	key                string
	monitor            *Monitor
	publish            func(string, string, bool)
	status             DeviceStatus
	updates            chan struct{}
	reportedRemaining  int
	countdownRemaining int
	countdownStarted   time.Time
}

// report reconciles actual device reports with the countdown and updates the
// shared snapshot. During uninterrupted cooking, repeated or decreasing raw
// readings cannot increase the estimate: some appliances report whole minutes.
// A real increase in the raw timer or a new cooking session starts a new
// countdown. Publication is serialized with ticks.
func (d *deviceTelemetry) report(s airfryer.State, err error, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	previous := d.status.State
	cooking := err == nil && s.Available && s.Status == "cooking" && s.RemainingSeconds != nil
	continuing := cooking && previous.Available && previous.Status == "cooking" && previous.RemainingSeconds != nil
	if s.RemainingSeconds != nil {
		reported := max(0, *s.RemainingSeconds)
		remaining := reported
		if continuing && reported <= d.reportedRemaining {
			// Keep the original time reference across coarse or stale readings.
			// The previous snapshot also bounds the estimate if a tick grabbed
			// the lock after now was captured but before this report.
			remaining = min(d.estimate(now), *previous.RemainingSeconds)
		}
		// A shorter actual timer corrects the estimate immediately; a raw
		// increase indicates an extension rather than a repeated minute value.
		if cooking && (!continuing || reported > d.reportedRemaining || reported < remaining) {
			remaining = reported
			d.countdownRemaining = remaining
			d.countdownStarted = now
			signal(d.updates)
		}
		d.reportedRemaining = reported
		// Treat each published snapshot as immutable, including its pointers.
		s.RemainingSeconds = &remaining
	} else {
		d.reportedRemaining = 0
	}
	if !cooking {
		d.countdownRemaining = 0
		d.countdownStarted = time.Time{}
	}
	d.status = DeviceStatus{State: s, Updated: now}
	if err != nil {
		d.status.State.Available = false
		d.status.Error = err.Error()
	}
	d.monitor.set(d.key, d.status)
	if err != nil {
		d.publish(d.key+"/available", "offline", true)
	} else {
		publishState(d.key+"/", d.status.State, d.publish)
	}
}

// estimate derives the countdown from its stable monotonic time reference,
// not from the most recent (possibly unchanged) appliance report.
// The caller holds mu.
func (d *deviceTelemetry) estimate(now time.Time) int {
	elapsed := now.Sub(d.countdownStarted) / time.Second
	if elapsed <= 0 {
		return d.countdownRemaining
	}
	if elapsed >= time.Duration(d.countdownRemaining) {
		return 0
	}
	return d.countdownRemaining - int(elapsed)
}

// tick estimates remaining time without accumulating drift or increasing the
// last published estimate if a ticker event predates a concurrent report.
func (d *deviceTelemetry) tick(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.status.State
	if !s.Available || s.Status != "cooking" || s.RemainingSeconds == nil || *s.RemainingSeconds == 0 {
		return
	}
	remaining := d.estimate(now)
	if remaining >= *s.RemainingSeconds {
		return
	}
	s.RemainingSeconds = &remaining
	d.status.State = s
	// Updated remains the timestamp of the last real device report.
	d.monitor.set(d.key, d.status)
	d.publish(d.key+"/remaining_seconds", strconv.Itoa(remaining), true)
	b, _ := json.Marshal(s)
	d.publish(d.key+"/state", string(b), true)
}

// run ticks until the worker is canceled, realigning the timer whenever
// a report starts a new countdown reference. Ordinary polling does not reset it.
func (d *deviceTelemetry) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.updates:
			// Align the next decrement with the new countdown reference.
			ticker.Reset(time.Second)
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			d.tick(time.Now())
		}
	}
}
