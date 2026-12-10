package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Controller owns polling, deadlines and profile replacement. UI callbacks only
// submit commands; networking never runs on the MyGo thread. Publications may
// come from any goroutine, so the UI must dispatch them to its own context.
type Controller struct {
	mu                  sync.Mutex
	ctx                 context.Context
	cancel              context.CancelFunc
	factory             func(Profile) (API, error)
	discover            func(context.Context) (Profile, error)
	publish             func(Snapshot)
	interval            time.Duration
	state               Snapshot
	session             *session
	profileRevision     uint64
	closed              bool
	terminalGeneration  uint64
	terminalCancel      context.CancelFunc
	profileGeneration   uint64
	selectionGeneration uint64
	selectionCtx        context.Context
	selectionCancel     context.CancelFunc
	fileGeneration      uint64
	fileCancel          context.CancelFunc
	watchGeneration     uint64
	watchCancel         context.CancelFunc
}

type session struct {
	ctx     context.Context
	api     API
	cancel  context.CancelFunc
	refresh chan struct{}
	done    chan struct{}
	redact  func(string) string
}

func NewController(ctx context.Context, publish func(Snapshot)) *Controller {
	ctx, cancel := context.WithCancel(ctx)
	return &Controller{
		ctx: ctx, cancel: cancel, publish: publish, factory: NewGAM, interval: 5 * time.Second,
		discover: func(ctx context.Context) (Profile, error) {
			configDir, err := os.UserConfigDir()
			if err != nil {
				return Profile{}, err
			}
			return discoverLocalProfile(ctx, filepath.Join(configDir, "gam"), defaultLocalProfileName)
		},
		state: InitialSnapshot(),
	}
}

func (c *Controller) Connect(profile Profile) error {
	return c.connect(profile, false, nil)
}

func (c *Controller) connect(profile Profile, onlyIfUnconfigured bool, expectedRevision *uint64) error {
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
	if onlyIfUnconfigured && c.state.Configured {
		c.mu.Unlock()
		api.Close()
		return nil
	}
	if expectedRevision != nil && c.profileRevision != *expectedRevision {
		c.mu.Unlock()
		api.Close()
		return nil
	}
	if c.session != nil {
		c.session.cancel()
	}
	c.closeTerminalLocked()
	c.closeSelectionLocked()
	c.stopTaskOutputLocked()
	ctx, cancel := context.WithCancel(c.ctx)
	sess := &session{ctx: ctx, api: api, cancel: cancel, refresh: make(chan struct{}, 1), done: make(chan struct{}), redact: profile.redact}
	c.session = sess
	c.profileRevision++
	revision := c.state.Revision + 1
	c.state = InitialSnapshot()
	c.state.Revision = revision
	c.state.Configured, c.state.Refreshing, c.state.Profile = true, true, profile.Info()
	c.profileGeneration++
	c.state.ProfileGeneration = c.profileGeneration
	c.selectionCtx, c.selectionCancel = context.WithCancel(ctx)
	c.state.SelectionGeneration = c.selectionGeneration
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go c.run(ctx, sess, api)
	return nil
}

// DiscoverLocal starts a non-blocking check of the default per-user GAM state
// directory. Failure is intentionally silent so the normal setup view remains.
func (c *Controller) DiscoverLocal() {
	c.discoverLocal(true)
}

// RediscoverLocal explicitly replaces the current session after a fresh local
// state check. It is used only by the user-triggered rediscovery action.
func (c *Controller) RediscoverLocal() {
	c.discoverLocal(false)
}

func (c *Controller) discoverLocal(onlyIfUnconfigured bool) {
	c.mu.Lock()
	if c.closed || c.ctx.Err() != nil || (onlyIfUnconfigured && c.state.Configured) {
		c.mu.Unlock()
		return
	}
	ctx := c.ctx
	// A newer rediscovery supersedes any earlier automatic/manual discovery.
	c.profileRevision++
	revision := c.profileRevision
	c.mu.Unlock()
	go func() {
		discoveryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		profile, err := c.discover(discoveryCtx)
		if err != nil || discoveryCtx.Err() != nil {
			return
		}
		if err := c.connect(profile, onlyIfUnconfigured, &revision); err != nil {
			return // Automatic discovery leaves the setup view available on failure.
		}
	}()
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
	c.closeTerminalLocked()
	c.profileRevision++
	c.closeSelectionLocked()
	c.stopTaskOutputLocked()
	c.profileGeneration++
	revision := c.state.Revision + 1
	c.state = InitialSnapshot()
	c.state.Revision = revision
	c.state.ProfileGeneration = c.profileGeneration
	c.state.SelectionGeneration = c.selectionGeneration
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *Controller) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.cancel()
	c.closeTerminalLocked()
	c.closeSelectionLocked()
	c.stopTaskOutputLocked()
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
	if conn := c.state.Terminal.Conn; conn != nil {
		c.state.Terminal.Outcome = conn.Outcome()
	}
	if c.state.Terminal.MachineID != "" && c.state.MachineError == "" && !c.terminalAvailableLocked() {
		c.closeTerminalLocked()
	}
	c.state.Revision++
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return true
}

func (c *Controller) snapshotLocked() Snapshot {
	snapshot := c.state
	snapshot.Machines = slices.Clone(snapshot.Machines)
	c.cloneWorkflowsLocked(&snapshot)
	if snapshot.Terminal.Outcome.Result != nil {
		result := *snapshot.Terminal.Outcome.Result
		snapshot.Terminal.Outcome.Result = &result
	}
	return snapshot
}

// SelectMachine invalidates an open or pending terminal synchronously, before
// any old asynchronous open can be accepted. It never changes durable jobs.
func (c *Controller) SelectMachine(id string) {
	c.mu.Lock()
	if c.closed || c.state.SelectedMachine == id {
		c.mu.Unlock()
		return
	}
	c.closeTerminalLocked()
	c.closeSelectionLocked()
	if c.session != nil {
		c.selectionCtx, c.selectionCancel = context.WithCancel(c.session.ctx)
	}
	c.stopTaskOutputLocked()
	c.state.SelectedMachine = id
	c.state.SelectionGeneration = c.selectionGeneration
	c.state.Files = FilesState{MachineID: id, Path: "."}
	c.state.MachineAction = ActionState{}
	c.state.Revision++
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *Controller) terminalAvailableLocked() bool {
	for _, m := range c.state.Machines {
		if m.ID == c.state.SelectedMachine {
			return m.State == "running" && m.Terminal
		}
	}
	return false
}

func (c *Controller) closeTerminalLocked() {
	c.terminalGeneration++
	if c.terminalCancel != nil {
		c.terminalCancel()
		c.terminalCancel = nil
	}
	if conn := c.state.Terminal.Conn; conn != nil {
		go conn.Close() //nolint:errcheck // Obsolete socket cleanup can race its existing close; no operation is retried.
	}
	c.state.Terminal = TerminalState{}
}

func (c *Controller) CloseTerminal() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	id, active := c.state.Terminal.MachineID, c.state.Terminal.Opening || c.state.Terminal.Conn != nil
	outcome := c.state.Terminal.Outcome
	if conn := c.state.Terminal.Conn; conn != nil {
		outcome = conn.Outcome()
	}
	c.closeTerminalLocked()
	if active {
		if outcome.Result == nil && outcome.Err == nil {
			outcome.Closed = true
		}
		c.state.Terminal = TerminalState{MachineID: id, Outcome: outcome}
	}
	c.state.Revision++
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

// TerminalCurrent also guards the UI's posted, asynchronous emulator creation.
func (c *Controller) TerminalCurrent(conn *TerminalConn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed && conn != nil && c.session != nil && c.state.Terminal.Conn == conn
}

func (c *Controller) OpenTerminal(cols, rows int) error {
	if _, err := terminalSize(cols, rows); err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed || c.session == nil || !c.terminalAvailableLocked() {
		c.mu.Unlock()
		return errors.New("请选择支持终端的运行中机器")
	}
	c.closeTerminalLocked()
	sess, id, generation := c.session, c.state.SelectedMachine, c.terminalGeneration
	ctx, cancel := context.WithCancel(sess.ctx)
	c.terminalCancel = cancel
	c.state.Terminal = TerminalState{MachineID: id, Opening: true}
	c.state.Revision++
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go func() {
		conn, err := sess.api.OpenTerminal(ctx, id, cols, rows)
		if !c.updateTerminal(sess, generation, func(s *TerminalState) {
			s.Opening = false
			if err != nil {
				s.Error = "终端连接失败；请检查机器、权限与网络"
			} else {
				s.Conn = conn
			}
		}) {
			if conn != nil {
				_ = conn.Close() //nolint:errcheck // A late socket must close even if cancellation already closed it.
			}
			return
		}
		if err != nil {
			cancel()
			return
		}
		<-conn.Done()
		c.updateTerminal(sess, generation, func(s *TerminalState) { s.Outcome = conn.Outcome() })
	}()
	return nil
}

func (c *Controller) updateTerminal(sess *session, generation uint64, apply func(*TerminalState)) bool {
	c.mu.Lock()
	if c.closed || c.session != sess || c.terminalGeneration != generation {
		c.mu.Unlock()
		return false
	}
	apply(&c.state.Terminal)
	c.state.Revision++
	snapshot := c.snapshotLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return true
}
