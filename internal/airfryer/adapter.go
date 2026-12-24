package airfryer

import (
	"context"
	"errors"
)

var ErrUnsupported = errors.New("unsupported or disabled appliance command")

// ErrCommandUnconfirmed means a write may have reached the appliance; never retry automatically.
var ErrCommandUnconfirmed = errors.New("appliance command outcome unconfirmed")

type State struct {
	Protocol           string   `json:"protocol,omitempty"`
	Capabilities       []string `json:"capabilities,omitempty"`
	ProbeRequired      *bool    `json:"probe_required,omitempty"`
	Available          bool     `json:"available"`
	Status             string   `json:"status"`
	Temperature        *int     `json:"temperature,omitempty"`
	CurrentTemperature *int     `json:"current_temperature,omitempty"`
	DurationSeconds    *int     `json:"duration_seconds,omitempty"`
	RemainingSeconds   *int     `json:"remaining_seconds,omitempty"`
	Fahrenheit         *bool    `json:"fahrenheit,omitempty"`
	Preset             *int     `json:"preset,omitempty"`
	DrawerOpen         *bool    `json:"drawer_open,omitempty"`
}

func (s State) Active() bool {
	switch s.Status {
	case "cooking", "pause", "precook", "maintain", "user_action", "setting", "parasetting":
		return true
	}
	return false
}

type Adapter interface {
	Read(context.Context) (State, error)
	Command(context.Context, string, string) error
}
