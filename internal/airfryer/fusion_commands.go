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

// validFusionTemperature enforces conservative temperature limits in the
// appliance-reported unit.
func validFusionTemperature(n int, unit *bool) bool {
	if unit == nil {
		return false
	}
	if *unit {
		return n >= 104 && n <= 392
	}
	return n >= 40 && n <= 200
}

// validFusionDuration accepts durations from one to sixty whole minutes.
func validFusionDuration(n int) bool { return n >= 60 && n <= 3600 && n%60 == 0 }

// Validate the numerical request before waking an appliance. A standby
// response need not contain the temperature unit; revalidate with the fresh
// unit after the wake. Unknown units never permit an actual settings write.
func validateFusionSetting(name, value string, unit *bool) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0, errors.New("setting must be an integer")
	}
	switch name {
	case "set_temperature":
		// If standby omitted the unit, reject values outside both ranges
		// before waking. The final validation always uses the reported unit.
		if (unit != nil && !validFusionTemperature(n, unit)) || (unit == nil && (n < 40 || n > 392)) {
			return 0, errors.New("temperature outside conservative supported range")
		}
	case "set_duration_seconds":
		if !validFusionDuration(n) {
			return 0, errors.New("duration must be 60–3600 seconds in whole minutes")
		}
	default:
		return 0, ErrUnsupported
	}
	return n, nil
}

// Only recognized commands and validated values can reach an NCP write.
func fusionCommandProperties(name, value string, s State, profile family) (map[string]any, error) {
	if !s.Available || profile == unknown {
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
			if profile.venus() {
				p["status"] = "mainmenu"
			}
		case "start", "resume":
			if (name == "start" && s.Status != profile.setting()) || (name == "resume" && s.Status != "pause") {
				return nil, errors.New("start requires setting state; resume requires pause state")
			}
			if profile.venus() && (s.ProbeRequired == nil || *s.ProbeRequired) {
				return nil, errors.New("heating requires confirmed manual non-probe mode")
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
		if s.Status != profile.idle() && s.Status != profile.setting() {
			return nil, errors.New("settings require idle or setting state")
		}
		if s.Fahrenheit == nil {
			return nil, errors.New("unknown appliance temperature unit")
		}
		n, err := validateFusionSetting(name, value, s.Fahrenheit)
		if err != nil {
			return nil, err
		}
		p["status"], p["temp_unit"] = profile.setting(), *s.Fahrenheit
		if profile.venus() {
			if s.ProbeRequired != nil && *s.ProbeRequired {
				return nil, errors.New("manual settings unavailable in probe mode")
			}
			delete(p, "temp_unit")
			p["probe_rqrd"] = false
		}
		if name == "set_temperature" {
			p["temp"] = n
		} else {
			if profile.venus() {
				p["total_time"] = n
			} else {
				p["time"] = n
			}
		}
	default:
		return nil, ErrUnsupported
	}
	return p, nil
}

// fusionStateConfirms checks fresh telemetry against the expected status
// and every required setting; a missing required field is not confirmation.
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
	if duration, ok := props["total_time"]; ok && (s.DurationSeconds == nil || *s.DurationSeconds != duration.(int)) {
		return false
	}
	if probe, ok := props["probe_rqrd"]; ok && s.ProbeRequired != nil && *s.ProbeRequired != probe.(bool) {
		return false
	}
	if unit, ok := props["temp_unit"]; ok && (s.Fahrenheit == nil || *s.Fahrenheit != unit.(bool)) {
		return false
	}
	return true
}

// Command performs an enabled FUSION operation after refreshing protocol
// and appliance state. Settings may wake a recognized sleeping appliance
// without heating. Start and resume require separate opt-in and additional
// safety checks. Writes are acknowledged and confirmed with fresh telemetry;
// an uncertain outcome must never be replayed automatically.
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
	setting := name == "set_temperature" || name == "set_duration_seconds"
	timeout := 40 * time.Second
	if setting {
		timeout = 90 * time.Second // allow shadow wake, rediscovery and NCP confirmation
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	f.port, f.controlPort = "", ""
	f.ports = fusionPorts{}
	f.profile = unknown
	s, err := f.Read(ctx)
	if err != nil {
		return errors.New("fresh appliance state unavailable")
	}
	// Only validated settings requests can wake a known standby airfryer.
	// A parked NCP may return only the correlated shadow standby fallback.
	// The separate shadow wake is non-heating; the cloud acknowledgement
	// alone does not prove that the appliance is awake.
	if setting && s.Available && s.Status == "standby" {
		if _, err := validateFusionSetting(name, value, s.Fahrenheit); err != nil {
			return err
		}
		if f.ports.ambiguous || (f.lastNCPRead && f.profile == unknown) || (!f.lastNCPRead && f.lastProfile == unknown && modelFamily(f.cfg.Model) == unknown) {
			return errors.New("unsupported FUSION appliance ports")
		}
		// Even advertised ports can be stale during sleep. Send the
		// non-heating power-on request before trying the idle transition.
		logger.Info("FUSION waking standby appliance via cloud shadow", "ncp_available", f.lastNCPRead, "control_advertised", f.ports.writable(f.profile))
		s, err = f.wakeSleeping(ctx, logger)
		if err != nil {
			return err
		}
		if s.Status == "standby" {
			logger.Info("FUSION waking standby appliance for settings")
			wake := map[string]any{"status": f.profile.idle()}
			s, err = f.writeAndConfirm(ctx, logger.With("phase", "wake"), wake, wake)
			if err != nil {
				return err
			}
			logger.Info("FUSION appliance wake acknowledged and idle confirmed")
		}
	}
	if !f.lastNCPRead || !f.ports.writable(f.profile) {
		return errors.New("supported FUSION control port or fresh state unavailable")
	}
	props, err := fusionCommandProperties(name, value, s, f.profile)
	if err != nil {
		return err
	}
	// Venus stop is a confirmed pause followed by mainmenu, not standby.
	if name == "stop" && f.profile.venus() && (s.Status == "cooking" || s.Status == "maintain" || s.Status == "user_action") {
		pause := map[string]any{"status": "pause"}
		if _, err = f.writeAndConfirm(ctx, logger.With("phase", "stop-pause"), pause, pause); err != nil {
			return err
		}
	}
	expected := props
	if setting && f.profile.venus() {
		propCount := len(props)
		if propCount == int(^uint(0)>>1) {
			return errors.New("command properties too large")
		}
		expected = make(map[string]any, propCount+1)
		for k, v := range props {
			expected[k] = v
		}
		expected["temp_unit"] = *s.Fahrenheit
	}
	if name == "start" || name == "resume" {
		// Confirmation must include the same cooking settings validated before the write.
		expected = map[string]any{"status": "cooking", "temp": *s.Temperature, "time": *s.DurationSeconds, "temp_unit": *s.Fahrenheit}
	}
	_, err = f.writeAndConfirm(ctx, logger.With("phase", "command"), props, expected)
	return err
}

// wakeSleeping uses the HomeID shadow power-on operation, not a cooking
// command. Never repeat the write; rediscover ports and require fresh NCP
// telemetry after the correlated shadow acknowledgement.
func (f *Fusion) wakeSleeping(ctx context.Context, logger *slog.Logger) (State, error) {
	if ctx.Err() != nil || f.client == nil || !f.client.IsConnectionOpen() {
		return State{}, errors.New("FUSION wake canceled or disconnected")
	}
	token, err := randomHex(8)
	if err != nil {
		return State{}, err
	}
	body, _ := json.Marshal(map[string]any{"clientToken": token, "state": map[string]any{"desired": map[string]bool{"powerOn": true}}})
	if err := waitRelay(ctx, f.client.Publish(f.shadow()+"/update", 1, false, body)); err != nil {
		return State{}, fmt.Errorf("%w: shadow wake delivery not confirmed", ErrCommandUnconfirmed)
	}
	ackCtx, cancelAck := context.WithTimeout(ctx, 8*time.Second)
	defer cancelAck()
	for {
		select {
		case <-ackCtx.Done():
			return State{}, fmt.Errorf("%w: shadow wake acknowledgement missing", ErrCommandUnconfirmed)
		case msg := <-f.messages:
			if msg.kind != "shadow_event" && msg.kind != "shadow_update_rejected" {
				continue
			}
			var reply struct {
				ClientToken string `json:"clientToken"`
				Code        int    `json:"code"`
			}
			if json.Unmarshal(msg.body, &reply) != nil || reply.ClientToken != token {
				continue
			}
			if msg.kind == "shadow_update_rejected" {
				logger.Warn("FUSION shadow wake rejected", "code", reply.Code)
				return State{}, errors.New("FUSION shadow wake rejected")
			}
			cancelAck()
			logger.Info("FUSION shadow wake acknowledged; rediscovering ports")
			return f.confirmSleepingWake(ctx, logger)
		}
	}
}

// confirmSleepingWake rediscovers the appliance ports and waits for
// fresh supported telemetry after the shadow wake acknowledgement.
func (f *Fusion) confirmSleepingWake(ctx context.Context, logger *slog.Logger) (State, error) {
	wakeCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	for wakeCtx.Err() == nil {
		f.port, f.controlPort = "", ""
		f.ports = fusionPorts{}
		f.profile = unknown
		s, err := f.Read(wakeCtx)
		if f.ports.ambiguous || (f.lastNCPRead && f.profile == unknown) {
			return State{}, errors.New("unsupported FUSION appliance ports after wake")
		}
		if err == nil && f.lastNCPRead && f.ports.writable(f.profile) {
			switch s.Status {
			case f.profile.idle(), f.profile.setting(), "standby":
				logger.Info("FUSION appliance ports restored after wake", "status", s.Status)
				return s, nil
			default:
				return State{}, errors.New("FUSION appliance not in safe settings state after wake")
			}
		}
		select {
		case <-wakeCtx.Done():
		case <-time.After(time.Second):
		}
	}
	return State{}, fmt.Errorf("%w: sleeping appliance did not restore supported NCP ports", ErrCommandUnconfirmed)
}

// writeAndConfirm never resends a write. It returns the freshly correlated
// state only after the NCP acknowledgement and confirmation both succeed.
func (f *Fusion) writeAndConfirm(ctx context.Context, logger *slog.Logger, props, expected map[string]any) (State, error) {
	if ctx.Err() != nil {
		return State{}, errors.New("FUSION command canceled before write")
	}
	if !f.lastNCPRead || !f.ports.writable(f.profile) {
		return State{}, errors.New("supported FUSION control port or fresh state unavailable")
	}
	profile, port := f.profile, f.controlPort
	cid, err := f.send(ctx, "setPort", port, props)
	if err != nil {
		return State{}, fmt.Errorf("%w: write delivery not confirmed", ErrCommandUnconfirmed)
	}
	ackCtx, stopAck := context.WithTimeout(ctx, 8*time.Second)
	defer stopAck()
	for {
		select {
		case <-ackCtx.Done():
			return State{}, fmt.Errorf("%w: NCP acknowledgement missing", ErrCommandUnconfirmed)
		case msg := <-f.messages:
			var r ncpReply
			if msg.kind != "ncp" || json.Unmarshal(msg.body, &r) != nil || r.CID != cid || r.Command != "setPort" || r.Type == "event" || r.Status == nil {
				continue
			}
			// A reply can omit data/portName. If it names a port, it must match.
			var data struct {
				Port string `json:"portName"`
			}
			if len(r.Data) > 0 && (json.Unmarshal(r.Data, &data) != nil || (data.Port != "" && data.Port != port)) {
				continue
			}
			logger.Info("FUSION NCP write acknowledgement", "status", *r.Status)
			if *r.Status != 0 {
				return State{}, fmt.Errorf("FUSION write rejected (NCP status %d)", *r.Status)
			}
			stopAck()
			confirmCtx, cancelConfirm := context.WithTimeout(ctx, 15*time.Second)
			defer cancelConfirm()
			for confirmCtx.Err() == nil {
				state, readErr := f.Read(confirmCtx)
				if readErr == nil && f.lastNCPRead && f.profile == profile && fusionStateConfirms(state, expected) {
					return state, nil
				}
				select {
				case <-confirmCtx.Done():
				case <-time.After(2 * time.Second):
				}
			}
			return State{}, fmt.Errorf("%w: acknowledged but requested state not observed", ErrCommandUnconfirmed)
		}
	}
}
