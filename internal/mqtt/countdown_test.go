// SPDX-License-Identifier: GPL-3.0-only
package mqtt

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/airfryer"
)

func TestCookingCountdown(t *testing.T) {
	m := &Monitor{}
	m.Reset()
	const key = "room/fryer"
	out := map[string]string{}
	count := 0
	d := &deviceTelemetry{key: key, monitor: m, publish: func(topic, value string, retain bool) {
		if !retain {
			t.Fatal("countdown state must be retained")
		}
		out[topic] = value
		count++
	}}
	start := time.Now()
	remaining := 5
	d.report(airfryer.State{Available: true, Status: "cooking", RemainingSeconds: &remaining}, nil, start)
	old := m.Get().Devices[key]
	check := func(want int) {
		t.Helper()
		s := m.Get().Devices[key]
		if s.State.RemainingSeconds == nil || *s.State.RemainingSeconds != want {
			t.Fatalf("snapshot: got %+v, want remaining %d", s.State, want)
		}
		if out[key+"/remaining_seconds"] != strconv.Itoa(want) {
			t.Fatalf("MQTT remaining_seconds: got %q, want %d", out[key+"/remaining_seconds"], want)
		}
		var payload airfryer.State
		if err := json.Unmarshal([]byte(out[key+"/state"]), &payload); err != nil ||
			payload.RemainingSeconds == nil || *payload.RemainingSeconds != want {
			t.Fatalf("MQTT state: got %s, want remaining %d", out[key+"/state"], want)
		}
	}
	check(5)
	count = 0
	d.tick(start.Add(999 * time.Millisecond))
	if count != 0 {
		t.Fatal("countdown published before a second elapsed")
	}
	d.tick(start.Add(time.Second))
	check(4)
	if count != 2 {
		t.Fatalf("a tick must publish exactly two retained topics, got %d", count)
	}
	d.tick(start.Add(3200 * time.Millisecond))
	check(2)
	d.tick(start.Add(6 * time.Second))
	check(0)
	count = 0
	d.tick(start.Add(9 * time.Second))
	check(0)
	if count != 0 {
		t.Fatal("countdown continued publishing after reaching zero")
	}
	if *old.State.RemainingSeconds != 5 || remaining != 5 || m.Get().Devices[key].Updated != start {
		t.Fatal("countdown mutated the adapter report, a previous snapshot or the report timestamp")
	}
	// The appliance remains authoritative, even if its own timer is extended.
	corrected := 10
	nextReport := start.Add(10 * time.Second)
	d.report(airfryer.State{Available: true, Status: "cooking", RemainingSeconds: &corrected}, nil, nextReport)
	check(10)
	d.tick(nextReport.Add(time.Second))
	check(9)
}

func TestCountdownOnlyWhileAvailableAndCooking(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    string
		available bool
		remaining *int
		err       error
	}{
		{"paused", "pause", true, countdownInt(8), nil},
		{"standby", "standby", true, countdownInt(8), nil},
		{"finished", "finish", true, countdownInt(8), nil},
		{"precooking", "precook", true, countdownInt(8), nil},
		{"offline", "cooking", false, countdownInt(8), nil},
		{"read failed", "cooking", true, countdownInt(8), errors.New("connection failed")},
		{"unknown time", "cooking", true, nil, nil},
		{"negative reported time", "cooking", true, countdownInt(-1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Monitor{}
			m.Reset()
			published := 0
			d := &deviceTelemetry{key: "room/fryer", monitor: m, publish: func(string, string, bool) { published++ }}
			now := time.Now()
			d.report(airfryer.State{Available: true, Status: "cooking", RemainingSeconds: countdownInt(10)}, nil, now)
			d.tick(now.Add(time.Second))
			d.report(airfryer.State{Available: tc.available, Status: tc.status, RemainingSeconds: tc.remaining}, tc.err, now.Add(2*time.Second))
			before := m.Get().Devices[d.key]
			published = 0
			d.tick(now.Add(5 * time.Second))
			after := m.Get().Devices[d.key]
			if published != 0 || before.State.RemainingSeconds != after.State.RemainingSeconds {
				t.Fatal("countdown changed after a non-cooking, unavailable or missing/zero-time report")
			}
			if tc.err != nil && after.State.Available {
				t.Fatal("failed read must mark the appliance unavailable")
			}
			if tc.remaining != nil && *tc.remaining < 0 && *after.State.RemainingSeconds != 0 {
				t.Fatal("negative remaining time was not clamped")
			}
		})
	}
}

func countdownInt(v int) *int { return &v }

// TestMinuteResolutionCountdown reproduces HD9285-style readings: every
// twenty seconds the appliance repeats the same value until a minute elapses.
func TestMinuteResolutionCountdown(t *testing.T) {
	m := &Monitor{}
	m.Reset()
	const key = "room/fryer"
	out := map[string]string{}
	d := &deviceTelemetry{key: key, monitor: m, updates: make(chan struct{}, 1), publish: func(topic, value string, retain bool) {
		out[topic] = value
	}}
	start := time.Now()
	report := func(seconds int, at time.Time) {
		d.report(airfryer.State{Available: true, Status: "cooking", RemainingSeconds: countdownInt(seconds)}, nil, at)
	}
	check := func(want int) {
		t.Helper()
		s := m.Get().Devices[key]
		if s.State.RemainingSeconds == nil || *s.State.RemainingSeconds != want {
			t.Fatalf("snapshot: got %+v, want remaining %d", s.State, want)
		}
		if out[key+"/remaining_seconds"] != strconv.Itoa(want) {
			t.Fatalf("MQTT remaining_seconds: got %q, want %d", out[key+"/remaining_seconds"], want)
		}
		var payload airfryer.State
		if err := json.Unmarshal([]byte(out[key+"/state"]), &payload); err != nil ||
			payload.RemainingSeconds == nil || *payload.RemainingSeconds != want {
			t.Fatalf("MQTT state: got %s, want remaining %d", out[key+"/state"], want)
		}
	}
	report(120, start)
	select {
	case <-d.updates:
	default:
		t.Fatal("initial report must start the countdown timer")
	}
	check(120)
	for sec := 1; sec <= 140; sec++ {
		now := start.Add(time.Duration(sec) * time.Second)
		want := max(0, 120-sec)
		if sec%20 == 0 {
			// A reply is delayed by a fraction of a second; this must not
			// reset the phase of the countdown or publish a stale raw value.
			reported := max(0, 120-(sec/60)*60)
			if sec == 120 {
				reported = 60 // Simulate one stale poll even at the end.
			}
			at := now.Add(250 * time.Millisecond)
			report(reported, at)
			check(want)
			if m.Get().Devices[key].Updated != at {
				t.Fatal("snapshot must retain the latest actual report time")
			}
			select {
			case <-d.updates:
				t.Fatal("ordinary polling reset the countdown timer")
			default:
			}
		}
		d.tick(now)
		check(want)
	}
}

func TestCountdownReconcilesRealChanges(t *testing.T) {
	m := &Monitor{}
	m.Reset()
	d := &deviceTelemetry{key: "room/fryer", monitor: m, publish: func(string, string, bool) {}}
	start := time.Now()
	report := func(status string, available bool, remaining *int, seconds int) {
		d.report(airfryer.State{Available: available, Status: status, RemainingSeconds: remaining}, nil,
			start.Add(time.Duration(seconds)*time.Second))
	}
	check := func(want int) {
		t.Helper()
		got := m.Get().Devices[d.key].State.RemainingSeconds
		if got == nil || *got != want {
			t.Fatalf("remaining = %v, want %d", got, want)
		}
	}
	report("cooking", true, countdownInt(180), 0)
	d.tick(start.Add(30 * time.Second))
	check(150)
	// A delayed tick and a report captured before the last published tick
	// must not temporarily increase the estimate.
	d.tick(start.Add(29 * time.Second))
	report("cooking", true, countdownInt(180), 29)
	check(150)
	// Accept a true downward correction and then a timer extension.
	report("cooking", true, countdownInt(60), 40)
	check(60)
	d.tick(start.Add(41 * time.Second))
	check(59)
	report("cooking", true, countdownInt(120), 45)
	check(120)
	d.tick(start.Add(46 * time.Second))
	check(119)
	// Stop estimating on pause; a subsequent cooking session reanchors.
	report("pause", true, countdownInt(120), 47)
	d.tick(start.Add(70 * time.Second))
	check(120)
	report("cooking", true, countdownInt(120), 75)
	d.tick(start.Add(76 * time.Second))
	check(119)
	// Unavailable or unknown time ends the current estimate.
	report("cooking", false, countdownInt(120), 80)
	report("cooking", true, countdownInt(120), 100)
	check(120)
	report("cooking", true, nil, 105)
	report("cooking", true, countdownInt(60), 115)
	d.tick(start.Add(116 * time.Second))
	check(59)
}
