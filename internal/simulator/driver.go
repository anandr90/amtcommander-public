// Package simulator is a local-only implementation of the device boundary.
package simulator

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

type Driver struct {
	mu         sync.Mutex
	power      map[string]string
	seen       map[string]int
	kvmEnabled map[string]bool
}

func New() *Driver {
	return &Driver{power: make(map[string]string), seen: make(map[string]int), kvmEnabled: make(map[string]bool)}
}

func (d *Driver) Probe(ctx context.Context, t amt.Target) (amt.Observation, error) {
	if err := ctx.Err(); err != nil {
		return amt.Observation{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seen[t.Address]++
	switch {
	case strings.EqualFold(t.Address, "offline.example.test"), strings.EqualFold(t.Address, "pending.example.test") && d.seen[t.Address] == 1:
		return amt.Observation{}, &amt.Failure{Kind: "unreachable", Message: "The simulated AMT endpoint is unreachable."}
	case strings.EqualFold(t.Address, "untrusted.example.test"):
		return amt.Observation{}, &amt.Failure{Kind: "trust", Message: "The simulated certificate is untrusted."}
	case t.Username == "" || t.Password == "" || t.Password == "rejected":
		return amt.Observation{}, &amt.Failure{Kind: "auth", Message: "The simulated device rejected the login."}
	}
	state := d.power[t.Address]
	if state == "" {
		state = "on"
	}
	return amt.Observation{
		Power: state, Capabilities: d.capabilities(t.Address),
		Inventory: map[string]string{"model": "Simulated Intel AMT machine", "firmware": "Simulator", "uuid": fmt.Sprintf("%x", sha256.Sum256([]byte(t.Address)))},
	}, nil
}

func (d *Driver) Power(ctx context.Context, t amt.Target, action string) error {
	if _, err := d.Probe(ctx, t); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch action {
	case "on", "restart":
		d.power[t.Address] = "on"
	case "off":
		d.power[t.Address] = "off"
	default:
		return &amt.Failure{Kind: "unsupported", Message: "Unsupported power action."}
	}
	return nil
}

func (d *Driver) capabilities(address string) amt.Capabilities {
	if address == "kvm-disabled.example.test" && !d.kvmEnabled[address] {
		return amt.Capabilities{DesktopStatus: "disabled", ListenerStatus: "disabled", SerialStatus: "listener-disabled"}
	}
	return amt.Capabilities{Desktop: true, Serial: true, DesktopStatus: "enabled", ListenerStatus: "enabled", SerialStatus: "enabled"}
}

func (d *Driver) EnableKVM(ctx context.Context, t amt.Target, allowListener bool) (amt.Capabilities, error) {
	obs, err := d.Probe(ctx, t)
	if err != nil {
		return amt.Capabilities{}, err
	}
	if obs.Inventory["uuid"] != t.ExpectedUUID {
		return amt.Capabilities{}, &amt.Failure{Kind: "identity", Message: "The simulated hardware identity changed."}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.capabilities(t.Address).ListenerStatus == "disabled" && !allowListener {
		return amt.Capabilities{}, &amt.Failure{Kind: "rejected", Message: "Confirm enabling the shared AMT redirection listener."}
	}
	d.kvmEnabled[t.Address] = true
	return d.capabilities(t.Address), nil
}
