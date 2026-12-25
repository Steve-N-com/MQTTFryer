// SPDX-License-Identifier: GPL-3.0-only

package mqtt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Steve-N-com/MQTTFryer/internal/airfryer"
	"github.com/Steve-N-com/MQTTFryer/internal/config"
)

const (
	maxBatchBytes   = 64 * 1024
	maxBatchDevices = 64
	maxBatchSteps   = 16
	batchRetries    = 5
	batchRetryDelay = time.Second
	batchTimeout    = 5 * time.Minute
)

type commandStep struct {
	name, value string
}

type deviceCommands struct {
	location, name string
	steps          []commandStep
}

// Consume tokens rather than unmarshalling into maps: JSON object member
// order is part of this MQTT protocol. Reject duplicates at every level.
func parseCommandBatch(payload []byte) ([]deviceCommands, error) {
	invalid := errors.New("invalid or oversized command batch")
	if len(payload) == 0 || len(payload) > maxBatchBytes || !utf8.Valid(payload) {
		return nil, invalid
	}
	d := json.NewDecoder(bytes.NewReader(payload))
	var batches []deviceCommands
	object := func(visit func(string) error) error {
		t, err := d.Token()
		if err != nil || t != json.Delim('{') {
			return invalid
		}
		seen := map[string]bool{}
		for d.More() {
			t, err := d.Token()
			key, ok := t.(string)
			if err != nil || !ok || key == "" || seen[key] {
				return invalid
			}
			seen[key] = true
			if err := visit(key); err != nil {
				return err
			}
		}
		t, err = d.Token()
		if err != nil || t != json.Delim('}') || len(seen) == 0 {
			return invalid
		}
		return nil
	}
	err := object(func(location string) error {
		if strings.ContainsAny(location, "/+#") {
			return invalid
		}
		return object(func(name string) error {
			if strings.ContainsAny(name, "/+#") || len(batches) >= maxBatchDevices {
				return invalid
			}
			b := deviceCommands{location: location, name: name}
			err := object(func(command string) error {
				if len(b.steps) >= maxBatchSteps {
					return invalid
				}
				t, err := d.Token()
				value, ok := t.(string)
				if err != nil || !ok {
					return invalid
				}
				b.steps = append(b.steps, commandStep{command, value})
				return nil
			})
			if err != nil {
				return err
			}
			batches = append(batches, b)
			return nil
		})
	})
	if err != nil {
		return nil, invalid
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, invalid
	}
	return batches, nil
}

// allowedBatchStep validates the configured command allowlist and basic
// payload ranges before an adapter performs device-specific validation.
func allowedBatchStep(d config.Device, step commandStep) bool {
	if step.name == "refresh" {
		return step.value == ""
	}
	if !commandPayloadAllowed(step.name, false, false, len(step.value)) {
		return false
	}
	for _, name := range commandNames(d) {
		if name == step.name {
			switch name {
			case "set_temperature", "set_duration_seconds":
				n, err := strconv.Atoi(strings.TrimSpace(step.value))
				if err != nil {
					return false
				}
				if name == "set_temperature" {
					return n >= 40 && n <= 392
				}
				return n >= 60 && n <= 3600 && n%60 == 0
			default:
				return true
			}
		}
	}
	return false
}

// Never expose attacker-controlled command names or values in logs/results.
func safeCommandName(name string) string {
	switch name {
	case "refresh", "pause", "stop", "set_temperature", "set_duration_seconds", "start", "resume":
		return name
	default:
		return "unsupported"
	}
}

// Enqueue a whole device sequence atomically. Separate device workers can
// execute independently; individual topics share the same bounded queue.
func queueCommandBatch(ctx context.Context, payload []byte, retained, duplicate bool, workers map[string]*worker) {
	if ctx.Err() != nil || retained || duplicate {
		slog.Warn("MQTT command batch ignored", "retained", retained, "duplicate", duplicate)
		return
	}
	batches, err := parseCommandBatch(payload)
	if err != nil {
		slog.Warn("MQTT command batch rejected", "reason", err.Error())
		return
	}
	received := time.Now()
	for _, batch := range batches {
		w := workers[batch.location+"/"+batch.name]
		if w == nil {
			slog.Warn("MQTT command batch contains unknown device")
			continue
		}
		select {
		case w.commands <- command{steps: batch.steps, batch: true, ctx: ctx, received: received}:
			slog.Info("MQTT command batch queued", "device", w.cfg.Key(), "commands", len(batch.steps))
		default:
			slog.Warn("MQTT command batch dropped; queue full", "device", w.cfg.Key())
		}
	}
}

// executeCommand runs a single command or an ordered device batch. The
// initial queue expiry is checked once, not between successfully run steps.
// Cancellation and uncertain writes always end the sequence; only errors
// known not to have applied a write are retried.
func executeCommand(job command, d config.Device, execute func(context.Context, string, string) error, publishResult func(string, string), retryDelay time.Duration) {
	logger := slog.With("device", d.Key())
	steps := job.steps
	if !job.batch {
		steps = []commandStep{{job.name, job.value}}
	}
	if len(steps) == 0 {
		return
	}
	if !job.fresh() {
		logger.Warn("MQTT command expired or connection lost", "command", safeCommandName(steps[0].name))
		publishResult(safeCommandName(steps[0].name), "rejected")
		return
	}
	ctx := job.ctx
	if job.batch {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, batchTimeout)
		defer cancel()
	}
	attempts := 1
	if job.batch {
		attempts += batchRetries
	}
	for i, step := range steps {
		name := safeCommandName(step.name)
		if ctx.Err() != nil || !allowedBatchStep(d, step) {
			logger.Warn("MQTT command rejected before execution", "command", name, "step", i+1)
			publishResult(name, "rejected")
			return
		}
		var err error
		for attempt := 1; attempt <= attempts; attempt++ {
			if ctx.Err() != nil {
				err = ctx.Err()
				break
			}
			logger.Info("MQTT command executing", "command", name, "step", i+1, "attempt", attempt, "max_attempts", attempts)
			err = execute(ctx, step.name, step.value)
			if err == nil || errors.Is(err, airfryer.ErrCommandUnconfirmed) || errors.Is(err, airfryer.ErrUnsupported) || ctx.Err() != nil || attempt == attempts {
				break
			}
			logger.Warn("MQTT command failed; retry scheduled", "command", name, "step", i+1, "retry", attempt)
			timer := time.NewTimer(retryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}
		result := "accepted"
		if errors.Is(err, airfryer.ErrCommandUnconfirmed) {
			result = "unconfirmed"
		} else if err != nil {
			result = "rejected"
		}
		publishResult(name, result)
		if err != nil || ctx.Err() != nil {
			logger.Warn("MQTT command sequence stopped", "command", name, "step", i+1, "result", result, "remaining", len(steps)-i-1)
			return
		}
	}
	if job.batch {
		logger.Info("MQTT command batch completed", "commands", len(steps))
	}
}
