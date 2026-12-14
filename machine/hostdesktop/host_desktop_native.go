//go:build windows || darwin

package hostdesktop

import "time"

func (d *HostDesktop) isAgentActivelyControlling() bool {
	d.lease.RLock()
	defer d.lease.RUnlock()
	if d.lease.OwnerLocked() != "agent" {
		return false
	}
	return d.agentActive || (!d.lastAgentActionAt.IsZero() && time.Since(d.lastAgentActionAt) <= 1500*time.Millisecond)
}

func nonempty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
