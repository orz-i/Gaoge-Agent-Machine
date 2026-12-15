package app

import (
	"context"
	"time"
)

// Each attempt owns its cancellation and acts as a generation token. Even a
// late completion after cancellation cannot publish over a newer attempt.
type localDiscovery struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (c *Controller) DiscoverLocal() { c.DiscoverLocalAt("") }

func (c *Controller) RediscoverLocal() { c.RediscoverLocalAt("") }

// DiscoverLocalAt checks local state only while unconfigured. An empty dir
// selects the default per-user GAM state directory.
func (c *Controller) DiscoverLocalAt(dir string) { c.discoverLocal(dir, true) }

// RediscoverLocalAt replaces a session only after live verification succeeds.
func (c *Controller) RediscoverLocalAt(dir string) { c.discoverLocal(dir, false) }

func (c *Controller) discoverLocal(dir string, onlyIfUnconfigured bool) {
	c.mu.Lock()
	if c.closed || c.ctx.Err() != nil || (onlyIfUnconfigured && c.state.Configured) {
		c.mu.Unlock()
		return
	}
	c.stopDiscoveryLocked()
	ctx, cancel := context.WithTimeout(c.ctx, 3*time.Second)
	attempt := &localDiscovery{ctx: ctx, cancel: cancel}
	c.discovery = attempt
	discover := c.discover
	c.state.Discovering, c.state.DiscoveryMessage = true, "正在检查本机 GAM 状态…"
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go func() {
		var profile Profile
		var err error
		if dir == "" {
			profile, err = discover(ctx)
		} else {
			profile, err = discoverLocalProfile(ctx, dir, defaultLocalProfileName)
		}
		if err == nil && ctx.Err() == nil {
			if err := c.connect(profile, attempt); err == nil {
				return
			}
		}
		c.discoveryFailed(attempt)
	}()
}

func (c *Controller) discoveryFailed(attempt *localDiscovery) {
	c.mu.Lock()
	if c.discovery != attempt || c.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	c.stopDiscoveryLocked()
	// Filesystem and server errors can contain private paths or credentials.
	c.state.DiscoveryMessage = "未能验证本机 GAM，请检查服务与状态目录"
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *Controller) stopDiscoveryLocked() {
	if c.discovery != nil {
		c.discovery.cancel()
		c.discovery = nil
	}
	c.state.Discovering = false
}
