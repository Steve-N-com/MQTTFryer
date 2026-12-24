package mqtt

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/airfryer"
	"github.com/Steve-N-com/MQTTFryer/internal/config"
)

func batchDevice(name string) config.Device {
	return config.Device{Location: "room", Name: name, Adapter: "fusion", AllowCommands: true, AllowStartCommands: true}
}

func TestParseBatchPreservesOrder(t *testing.T) {
	payload := []byte(`{"room":{"one":{"set_temperature":"200","set_duration_seconds":"480","start":""},"two":{"refresh":"","stop":""}},"other":{"three":{"pause":""}}}`)
	got, err := parseCommandBatch(payload)
	want := []deviceCommands{
		{"room", "one", []commandStep{{"set_temperature", "200"}, {"set_duration_seconds", "480"}, {"start", ""}}},
		{"room", "two", []commandStep{{"refresh", ""}, {"stop", ""}}},
		{"other", "three", []commandStep{{"pause", ""}}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestBatchInvalidJSON(t *testing.T) {
	for _, input := range []string{
		`{}`, `[]`, `{"room":{}}`, `{"room":{"one":{}}}`,
		`{"room":{"one":{"start":null}}}`, `{"room":{"one":{"set_temperature":200}}}`,
		`{"room":{"one":{"start":[]}}}`, `{"room":{"one":{"start":""}}}{}`,
		`{"room":{"one":{"start":"","start":""}}}`,
		`{"room":{"one":{"start":""},"one":{"stop":""}}}`,
		`{"room":{"one":{"start":""}},"room":{"two":{"start":""}}}`,
		`{"room/other":{"one":{"start":""}}}`, `{"room":{"one":{"start":""}}`,
		strings.Repeat(" ", maxBatchBytes+1),
	} {
		if got, err := parseCommandBatch([]byte(input)); err == nil || got != nil {
			t.Fatalf("accepted malformed batch %q", input[:min(len(input), 100)])
		}
	}
}

func TestQueueBatchIsolationAndAdmission(t *testing.T) {
	one := &worker{cfg: batchDevice("one"), commands: make(chan command, 1)}
	two := &worker{cfg: batchDevice("two"), commands: make(chan command, 1)}
	workers := map[string]*worker{one.cfg.Key(): one, two.cfg.Key(): two}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	payload := []byte(`{"room":{"one":{"stop":""},"two":{"refresh":""},"unknown":{"start":""}}}`)
	queueCommandBatch(ctx, payload, true, false, workers)
	queueCommandBatch(ctx, payload, false, true, workers)
	queueCommandBatch(ctx, []byte(`{"room":{"one":{"stop":""},"two":{"refresh":null}}}`), false, false, workers)
	if len(one.commands) != 0 || len(two.commands) != 0 {
		t.Fatal("invalid batch queued")
	}
	// A full queue for one device cannot block another.
	one.commands <- command{name: "pause"}
	queueCommandBatch(ctx, payload, false, false, workers)
	if len(one.commands) != 1 || len(two.commands) != 1 {
		t.Fatal("incorrect queue isolation")
	}
	if got := <-one.commands; got.name != "pause" {
		t.Fatal("existing command replaced")
	}
	if got := <-two.commands; !got.batch || !got.fresh() || len(got.steps) != 1 || got.steps[0].name != "refresh" {
		t.Fatal("incorrect queued batch")
	}
	cancel()
	queueCommandBatch(ctx, payload, false, false, workers)
	if len(one.commands) != 0 || len(two.commands) != 0 {
		t.Fatal("disconnected batch queued")
	}
}

func TestBatchRetriesAndOrder(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failures    int
		failure     error
		wantCalls   []string
		wantResults []string
	}{
		{"success after fifth retry", 5, errors.New("temporary"), []string{"set_temperature", "set_temperature", "set_temperature", "set_temperature", "set_temperature", "set_temperature", "set_duration_seconds", "start"}, []string{"set_temperature: accepted", "set_duration_seconds: accepted", "start: accepted"}},
		{"six failures", 6, errors.New("temporary"), []string{"set_temperature", "set_temperature", "set_temperature", "set_temperature", "set_temperature", "set_temperature"}, []string{"set_temperature: rejected"}},
		{"uncertain", 1, airfryer.ErrCommandUnconfirmed, []string{"set_temperature"}, []string{"set_temperature: unconfirmed"}},
		{"unsupported", 1, airfryer.ErrUnsupported, []string{"set_temperature"}, []string{"set_temperature: rejected"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := command{batch: true, ctx: context.Background(), received: time.Now(), steps: []commandStep{{"set_temperature", "200"}, {"set_duration_seconds", "480"}, {"start", ""}}}
			var calls, results []string
			executeCommand(job, batchDevice("one"), func(_ context.Context, name, value string) error {
				calls = append(calls, name)
				if name == "set_temperature" && len(calls) <= tc.failures {
					return tc.failure
				}
				return nil
			}, func(name, result string) { results = append(results, name+": "+result) }, 0)
			if !reflect.DeepEqual(calls, tc.wantCalls) || !reflect.DeepEqual(results, tc.wantResults) {
				t.Fatalf("calls %v, results %v", calls, results)
			}
		})
	}
}

func TestBatchStopsAtRejectedStep(t *testing.T) {
	for _, tc := range []struct {
		name          string
		steps         []commandStep
		disabledStart bool
		expected      []string
	}{
		{"invalid setting payload", []commandStep{{"set_duration_seconds", "61"}, {"start", ""}}, false, nil},
		{"invalid start payload", []commandStep{{"set_temperature", "200"}, {"start", "bad"}, {"stop", ""}}, false, []string{"set_temperature"}},
		{"disabled start", []commandStep{{"set_temperature", "200"}, {"start", ""}, {"stop", ""}}, true, []string{"set_temperature"}},
		{"unknown command", []commandStep{{"set_temperature", "200"}, {"private-value", ""}, {"start", ""}}, false, []string{"set_temperature"}},
		{"refresh", []commandStep{{"refresh", ""}, {"set_temperature", "200"}, {"start", ""}}, false, []string{"refresh", "set_temperature", "start"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := batchDevice("one")
			d.AllowStartCommands = !tc.disabledStart
			job := command{batch: true, ctx: context.Background(), received: time.Now(), steps: tc.steps}
			var calls []string
			executeCommand(job, d, func(_ context.Context, name, value string) error { calls = append(calls, name); return nil }, func(name, result string) {}, 0)
			if !reflect.DeepEqual(calls, tc.expected) {
				t.Fatalf("calls: %v", calls)
			}
		})
	}
}

func TestBatchCancellationAndIndividualRetryPolicy(t *testing.T) {
	d := batchDevice("one")
	ctx, cancel := context.WithCancel(context.Background())
	job := command{batch: true, ctx: ctx, received: time.Now(), steps: []commandStep{{"set_temperature", "180"}, {"start", ""}}}
	count := 0
	executeCommand(job, d, func(_ context.Context, name, value string) error { count++; cancel(); return errors.New("failed") }, func(name, result string) {}, 0)
	if count != 1 {
		t.Fatal("retried after cancellation")
	}
	job.ctx = context.Background()
	job.received = time.Now().Add(-11 * time.Second)
	executeCommand(job, d, func(_ context.Context, name, value string) error { count++; return nil }, func(name, result string) {}, 0)
	if count != 1 {
		t.Fatal("expired batch executed")
	}
	individual := command{name: "set_temperature", value: "180", ctx: context.Background(), received: time.Now()}
	executeCommand(individual, d, func(_ context.Context, name, value string) error { count++; return errors.New("failed") }, func(name, result string) {}, 0)
	if count != 2 {
		t.Fatal("individual command unexpectedly retried")
	}
}

func TestBatchDoesNotRestartSuccessfulSteps(t *testing.T) {
	job := command{batch: true, ctx: context.Background(), received: time.Now(), steps: []commandStep{{"set_temperature", "200"}, {"set_duration_seconds", "480"}, {"start", ""}}}
	var calls []string
	executeCommand(job, batchDevice("one"), func(_ context.Context, name, value string) error {
		calls = append(calls, name)
		if name == "set_duration_seconds" {
			return errors.New("failed")
		}
		return nil
	}, func(name, result string) {}, 0)
	want := []string{"set_temperature", "set_duration_seconds", "set_duration_seconds", "set_duration_seconds", "set_duration_seconds", "set_duration_seconds", "set_duration_seconds"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("got %v", calls)
	}
}
