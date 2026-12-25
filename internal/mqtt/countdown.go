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
	mu                sync.Mutex
	key               string
	monitor           *Monitor
	publish           func(string, string, bool)
	status            DeviceStatus
	updates           chan struct{}
	reportedRemaining int
}

// report replaces the estimate with a real device report, clamps negative
// remaining times, updates the shared snapshot, and publishes device state.
// It serializes publication with ticks so stale estimates cannot overtake
// fresh reports.
func (d *deviceTelemetry) report(s airfryer.State, err error, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reportedRemaining = 0
	if s.RemainingSeconds != nil {
		d.reportedRemaining = max(0, *s.RemainingSeconds)
		// Treat each published snapshot as immutable, including its pointers.
		remaining := d.reportedRemaining
		s.RemainingSeconds = &remaining
	}
	d.status = DeviceStatus{State: s, Updated: now}
	if err != nil {
		d.status.State.Available = false
		d.status.Error = err.Error()
	}
	d.monitor.set(d.key, d.status)
	signal(d.updates)
	if err != nil {
		d.publish(d.key+"/available", "offline", true)
	} else {
		publishState(d.key+"/", d.status.State, d.publish)
	}
}

// tick estimates remaining time from elapsed monotonic time since the last
// real appliance report, so delayed ticks do not accumulate drift.
func (d *deviceTelemetry) tick(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.status.State
	if !s.Available || s.Status != "cooking" || s.RemainingSeconds == nil || *s.RemainingSeconds == 0 {
		return
	}
	elapsed := now.Sub(d.status.Updated) / time.Second
	if elapsed <= 0 {
		return
	}
	remaining := 0
	if elapsed < time.Duration(d.reportedRemaining) {
		remaining = d.reportedRemaining - int(elapsed)
	}
	if remaining == *s.RemainingSeconds {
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
// an actual device report replaces the countdown estimate.
func (d *deviceTelemetry) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.updates:
			// Align the next decrement with a newly received appliance report.
			ticker.Reset(time.Second)
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			d.tick(time.Now())
		}
	}
}
