package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// Controller owns polling, deadlines and profile replacement. UI callbacks only
// submit commands; networking never runs on the MyGo thread. Publications may
// come from any goroutine, so the UI must dispatch them to its own context.
type Controller struct {
	mu       sync.Mutex
	ctx      context.Context
	factory  func(Profile) (API, error)
	publish  func(Snapshot)
	interval time.Duration
	state    Snapshot
	session  *session
	closed   bool
}

type session struct {
	cancel  context.CancelFunc
	refresh chan struct{}
	done    chan struct{}
}

func NewController(ctx context.Context, publish func(Snapshot)) *Controller {
	return &Controller{ctx: ctx, publish: publish, factory: NewGAM, interval: 5 * time.Second, state: InitialSnapshot()}
}

func (c *Controller) Connect(profile Profile) error {
	api, err := c.factory(profile)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed || c.ctx.Err() != nil {
		c.mu.Unlock()
		api.Close()
		return errors.New("工作台已关闭")
	}
	if c.session != nil {
		c.session.cancel()
	}
	ctx, cancel := context.WithCancel(c.ctx)
	sess := &session{cancel: cancel, refresh: make(chan struct{}, 1), done: make(chan struct{})}
	c.session = sess
	revision := c.state.Revision + 1
	c.state = InitialSnapshot()
	c.state.Revision = revision
	c.state.Configured, c.state.Refreshing, c.state.Profile = true, true, profile.Info()
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go c.run(ctx, sess, api)
	return nil
}

func (c *Controller) Refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil && !c.closed {
		select {
		case c.session.refresh <- struct{}{}:
		default:
		}
	}
}

func (c *Controller) Disconnect() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if c.session != nil {
		c.session.cancel()
		c.session = nil
	}
	revision := c.state.Revision + 1
	c.state = InitialSnapshot()
	c.state.Revision = revision
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *Controller) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.session != nil {
		c.session.cancel()
		c.session = nil
	}
}

func (c *Controller) run(ctx context.Context, sess *session, api API) {
	defer close(sess.done)
	defer api.Close()
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		result := api.Read(requestCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if !c.update(sess, func(s *Snapshot) {
			// Keep the last error occurrence through later successful polls.
			if result.Status.LastError == "" {
				result.Status.LastError, result.Status.LastErrorAt = s.Status.LastError, s.Status.LastErrorAt
			}
			s.Status = result.Status
			s.Machines, s.MachineError, s.MachinesAt = result.Machines, result.MachineError, result.MachinesAt
			s.Refreshing = false
		}) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-sess.refresh:
		}
		if !c.update(sess, func(s *Snapshot) { s.Refreshing = true }) {
			return
		}
	}
}

func (c *Controller) update(sess *session, apply func(*Snapshot)) bool {
	c.mu.Lock()
	if c.closed || c.session != sess {
		c.mu.Unlock()
		return false
	}
	apply(&c.state)
	c.state.Revision++
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return true
}

func (c *Controller) snapshotLocked() Snapshot {
	snapshot := c.state
	snapshot.Machines = slices.Clone(snapshot.Machines)
	return snapshot
}
