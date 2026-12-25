// Package airfryer provides the appliance-side transport adapters and a common
// telemetry model. Local SPECTRE/Venus endpoints and FUSION cloud relay are
// detected conservatively from authenticated device responses.
//
// Transport adapters own real device I/O; estimates published by the MQTT
// layer must never be treated as confirmation of an appliance command.
package airfryer

import (
	"context"
	"errors"
)

// ErrUnsupported identifies a command disabled by configuration or unsupported
// by the detected transport or appliance family. It must not be retried.
var ErrUnsupported = errors.New("unsupported or disabled appliance command")

// ErrCommandUnconfirmed means a write may have reached the appliance; never retry automatically.
var ErrCommandUnconfirmed = errors.New("appliance command outcome unconfirmed")

// State contains normalized, validated device telemetry and advertised capabilities.
// A nil optional field means the appliance did not report a usable value; zero
// and false are valid, distinct values. Status is the vendor's normalized
// state string. Temperature fields use the reported Fahrenheit flag.
type State struct {
	Protocol           string   `json:"protocol,omitempty"`
	Capabilities       []string `json:"capabilities,omitempty"`
	ProbeRequired      *bool    `json:"probe_required,omitempty"`
	Available          bool     `json:"available"`
	Status             string   `json:"status"`
	Temperature        *int     `json:"temperature,omitempty"`
	CurrentTemperature *int     `json:"current_temperature,omitempty"`
	DurationSeconds    *int     `json:"duration_seconds,omitempty"`
	RemainingSeconds   *int     `json:"remaining_seconds,omitempty"` // Remaining time in seconds, possibly estimated by the bridge.
	Fahrenheit         *bool    `json:"fahrenheit,omitempty"`
	Preset             *int     `json:"preset,omitempty"`
	DrawerOpen         *bool    `json:"drawer_open,omitempty"`
}

// Active reports states that require active polling, including paused and
// settings states. It is not a guarantee that the appliance is heating.
func (s State) Active() bool {
	switch s.Status {
	case "cooking", "pause", "precook", "maintain", "user_action", "setting", "parasetting":
		return true
	}
	return false
}

// Adapter defines the device operations used by a single bridge worker.
// Read obtains fresh telemetry; Command validates and performs an enabled
// operation. An uncertain command outcome returns [ErrCommandUnconfirmed].
type Adapter interface {
	Read(context.Context) (State, error)
	Command(context.Context, string, string) error
}
