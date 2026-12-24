// SPDX-License-Identifier: GPL-3.0-only
// FUSION NCP control mapping adapted from Philips HomeID for Home Assistant
// (BSD-2-Clause; see THIRD_PARTY_NOTICES.md).
package airfryer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// HD928x uses Status and Control. Do not guess a writable port or use this
// mapping for Venus appliances, whose status transitions differ.
func findFusionControlPort(data json.RawMessage) string {
	var ports []struct {
		Name      string `json:"portName"`
		Direction string `json:"direction"`
	}
	if json.Unmarshal(data, &ports) != nil {
		return ""
	}
	found := false
	for _, p := range ports {
		switch p.Name {
		case "venusaf_s", "venusaf_c", "devcurst_s":
			return ""
		case "Control":
			found = found || p.Direction == "write"
		}
	}
	if found {
		return "Control"
	}
	return ""
}

func validFusionTemperature(n int, unit *bool) bool {
	if unit == nil {
		return false
	}
	if *unit {
		return n >= 104 && n <= 392
	}
	return n >= 40 && n <= 200
}

func validFusionDuration(n int) bool { return n >= 60 && n <= 3600 && n%60 == 0 }

// Only recognized commands and validated values can reach an NCP write.
func fusionCommandProperties(name, value string, s State) (map[string]any, error) {
	if !s.Available {
		return nil, errors.New("fresh appliance state unavailable")
	}
	p := map[string]any{}
	switch name {
	case "pause", "stop", "start", "resume":
		if value != "" {
			return nil, errors.New("command requires empty payload")
		}
		switch name {
		case "pause":
			if s.Status != "cooking" {
				return nil, errors.New("pause requires cooking state")
			}
			p["status"] = "pause"
		case "stop":
			if !s.Active() {
				return nil, errors.New("stop requires active appliance state")
			}
			p["status"] = "standby"
		case "start", "resume":
			if (name == "start" && s.Status != "setting") || (name == "resume" && s.Status != "pause") {
				return nil, errors.New("start requires setting state; resume requires pause state")
			}
			if s.DrawerOpen == nil || *s.DrawerOpen {
				return nil, errors.New("heating requires confirmed closed drawer")
			}
			if s.Temperature == nil || !validFusionTemperature(*s.Temperature, s.Fahrenheit) ||
				s.DurationSeconds == nil || !validFusionDuration(*s.DurationSeconds) {
				return nil, errors.New("heating requires valid reported temperature, unit and duration")
			}
			if name == "resume" && (s.RemainingSeconds == nil || *s.RemainingSeconds <= 0 || *s.RemainingSeconds > *s.DurationSeconds) {
				return nil, errors.New("resume requires valid remaining time")
			}
			p["status"] = "cooking"
		}
	case "set_temperature", "set_duration_seconds":
		if s.Status != "idle" && s.Status != "setting" {
			return nil, errors.New("settings require idle or setting state")
		}
		if s.Fahrenheit == nil {
			return nil, errors.New("unknown appliance temperature unit")
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return nil, errors.New("setting must be an integer")
		}
		p["status"], p["temp_unit"] = "setting", *s.Fahrenheit
		if name == "set_temperature" {
			if !validFusionTemperature(n, s.Fahrenheit) {
				return nil, errors.New("temperature outside conservative supported range")
			}
			p["temp"] = n
		} else {
			if !validFusionDuration(n) {
				return nil, errors.New("duration must be 60–3600 seconds in whole minutes")
			}
			p["time"] = n
		}
	default:
		return nil, ErrUnsupported
	}
	return p, nil
}

func fusionStateConfirms(s State, props map[string]any) bool {
	if !s.Available {
		return false
	}
	status := props["status"].(string)
	if s.Status != status && !(status == "standby" && s.Status == "idle") {
		return false
	}
	if temp, ok := props["temp"]; ok && (s.Temperature == nil || *s.Temperature != temp.(int)) {
		return false
	}
	if duration, ok := props["time"]; ok && (s.DurationSeconds == nil || *s.DurationSeconds != duration.(int)) {
		return false
	}
	if unit, ok := props["temp_unit"]; ok && (s.Fahrenheit == nil || *s.Fahrenheit != unit.(bool)) {
		return false
	}
	return true
}

func (f *Fusion) Command(ctx context.Context, name, value string) (err error) {
	loggedName := "unsupported"
	switch name {
	case "pause", "stop", "set_temperature", "set_duration_seconds", "start", "resume":
		loggedName = name
	}
	logger := slog.With("device", f.cfg.Key(), "command", loggedName)
	logger.Info("FUSION command requested")
	defer func() {
		if errors.Is(err, ErrCommandUnconfirmed) {
			logger.Warn("FUSION command outcome unconfirmed", "reason", err.Error())
		} else if err != nil {
			logger.Warn("FUSION command rejected", "reason", err.Error())
		} else {
			logger.Info("FUSION command acknowledged and state confirmed")
		}
	}()
	if !f.cfg.AllowCommands || loggedName == "unsupported" || ((name == "start" || name == "resume") && !f.cfg.AllowStartCommands) {
		return ErrUnsupported
	}
	// The initial implementation is deliberately limited to the known HD928x
	// protocol family. Other devices remain read-only pending verification.
	if !strings.HasPrefix(strings.ToUpper(f.cfg.Model), "HD928") {
		return errors.New("FUSION commands require a configured HD928x model")
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	f.port, f.controlPort = "", ""
	s, err := f.Read(ctx)
	if err != nil {
		return errors.New("fresh appliance state unavailable")
	}
	if !f.lastNCPRead || f.port != "Status" || f.controlPort != "Control" {
		return errors.New("supported FUSION control port or fresh state unavailable")
	}
	props, err := fusionCommandProperties(name, value, s)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errors.New("FUSION command canceled before write")
	}
	cid, err := f.send(ctx, "setPort", f.controlPort, props)
	if err != nil {
		return fmt.Errorf("%w: write delivery not confirmed", ErrCommandUnconfirmed)
	}
	ackCtx, stopAck := context.WithTimeout(ctx, 8*time.Second)
	defer stopAck()
	for {
		select {
		case <-ackCtx.Done():
			return fmt.Errorf("%w: NCP acknowledgement missing", ErrCommandUnconfirmed)
		case msg := <-f.messages:
			var r ncpReply
			if msg.kind != "ncp" || json.Unmarshal(msg.body, &r) != nil || r.CID != cid || r.Command != "setPort" || r.Type == "event" || r.Status == nil {
				continue
			}
			// A reply can omit data/portName. If it does name a port, it must match.
			var data struct {
				Port string `json:"portName"`
			}
			if len(r.Data) > 0 && (json.Unmarshal(r.Data, &data) != nil || (data.Port != "" && data.Port != f.controlPort)) {
				continue
			}
			logger.Info("FUSION NCP write acknowledgement", "status", *r.Status)
			if *r.Status != 0 {
				return fmt.Errorf("FUSION write rejected (NCP status %d)", *r.Status)
			}
			stopAck()
			expected := props
			if name == "start" || name == "resume" {
				// Confirmation must include the same cooking settings that
				// were validated before the heating command was sent.
				expected = map[string]any{"status": "cooking", "temp": *s.Temperature, "time": *s.DurationSeconds, "temp_unit": *s.Fahrenheit}
			}
			// Never resend a write, even on timeout or a busy response.
			confirmCtx, cancelConfirm := context.WithTimeout(ctx, 15*time.Second)
			defer cancelConfirm()
			for confirmCtx.Err() == nil {
				state, readErr := f.Read(confirmCtx)
				if readErr == nil && f.lastNCPRead && fusionStateConfirms(state, expected) {
					return nil
				}
				select {
				case <-confirmCtx.Done():
				case <-time.After(2 * time.Second):
				}
			}
			return fmt.Errorf("%w: acknowledged but requested state not observed", ErrCommandUnconfirmed)
		}
	}
}
