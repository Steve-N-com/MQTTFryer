package airfryer

import (
	"context"
	"errors"
)

var ErrUnsupported = errors.New("Philips HD9285 protocol not yet implemented; no device commands sent")

type State struct {
	Available        bool   `json:"available"`
	Status           string `json:"status"`
	Temperature      int    `json:"temperature,omitempty"`
	RemainingSeconds int    `json:"remaining_seconds,omitempty"`
}
type Adapter interface {
	Read(ctx context.Context) (State, error)
	Command(ctx context.Context, name string, value string) error
}
type Unsupported struct{}

func (Unsupported) Read(context.Context) (State, error) {
	return State{Status: "unsupported"}, ErrUnsupported
}
func (Unsupported) Command(context.Context, string, string) error { return ErrUnsupported }
