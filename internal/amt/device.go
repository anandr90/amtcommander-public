// Package amt defines the device operations shared by the fleet and console services.
package amt

import "context"

// Target is for backend use only. Its fields must never be marshaled to a client.
type Target struct {
	ExpectedUUID string       `json:"-"`
	ID           string       `json:"-"`
	Address      string       `json:"-"`
	Username     string       `json:"-"`
	Password     string       `json:"-"`
	Revision     int64        `json:"-"`
	Capabilities Capabilities `json:"-"`
}

type Capabilities struct {
	Desktop        bool   `json:"desktop"`
	Serial         bool   `json:"serial"`
	DesktopStatus  string `json:"desktopStatus,omitempty"`
	SerialStatus   string `json:"serialStatus,omitempty"`
	ListenerStatus string `json:"listenerStatus,omitempty"`
}

type Observation struct {
	Power        string            `json:"power"`
	Capabilities Capabilities      `json:"capabilities"`
	Inventory    map[string]string `json:"inventory,omitempty"`
}

// Failure classifies an AMT error without exposing credentials or transport logs.
type Failure struct {
	Kind    string
	Message string
}

func (e *Failure) Error() string { return e.Message }

type Driver interface {
	Probe(context.Context, Target) (Observation, error)
	Power(context.Context, Target, string) error
	EnableKVM(context.Context, Target, bool) (Capabilities, error)
}
