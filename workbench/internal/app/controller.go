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
	attempt             *connectionAttempt
	closed              bool
	profileGeneration   uint64
	selectionGeneration uint64
	selectionCtx        context.Context
	selectionCancel     context.CancelFunc

	tasks     *taskRunner
	files     *fileManager
	terminal  *terminalManager
	desktop   *desktopManager
	mobile    *mobileManager
	workflows *workflowRunner
}

type taskRunner struct {
	*Controller
	watchGeneration uint64
	watchCancel     context.CancelFunc
}

type fileManager struct {
	*Controller
	fileGeneration uint64
	fileCancel     context.CancelFunc
}

type terminalManager struct {
	*Controller
	terminalGeneration uint64
	terminalCancel     context.CancelFunc
}

type workflowRunner struct{ *Controller }

type session struct {
	ctx     context.Context
	api     API
	cancel  context.CancelFunc
	ticker  *time.Ticker
	refresh chan struct{}
	done    chan struct{}
	redact  func(string) string
}

func NewController(ctx context.Context, publish func(Snapshot)) *Controller {
	ctx, cancel := context.WithCancel(ctx)
	c := &Controller{
		ctx: ctx, cancel: cancel, publish: publish, factory: NewGAM, interval: defaultRefreshSeconds * time.Second,
		discover: func(ctx context.Context) (Profile, error) {
			configDir, err := os.UserConfigDir()
			if err != nil {
				return Profile{}, err
			}
			return discoverLocalProfile(ctx, filepath.Join(configDir, "gam"), defaultLocalProfileName)
		},
		state: InitialSnapshot(),
	}
	c.tasks = &taskRunner{Controller: c}
	c.files = &fileManager{Controller: c}
	c.terminal = &terminalManager{Controller: c}
	c.desktop = &desktopManager{Controller: c}
	c.mobile = &mobileManager{Controller: c}
	c.workflows = &workflowRunner{Controller: c}
	return c
}

// Begin the attempt synchronously to order UI commands, but never hold the
// controller lock (or block the native event loop) during network admission.
func (c *Controller) ConnectAsync(profile Profile, done func(error)) {
	run := c.beginManual(profile)
	go func() { done(run()) }()
}

func (c *Controller) Connect(profile Profile) error { return c.beginManual(profile)() }

func (c *Controller) beginManual(profile Profile) func() error {
	c.mu.Lock()
	if c.closed || c.ctx.Err() != nil {
		c.mu.Unlock()
		return func() error { return context.Canceled }
	}
	wasDiscovering := c.state.Discovering
	attempt := c.newAttemptLocked(false)
	if wasDiscovering {
		c.state.DiscoveryMessage = ""
		snapshot := c.changedLocked()
		c.mu.Unlock()
		c.publish(snapshot)
	} else {
		c.mu.Unlock()
	}
	return func() error {
		err := c.connect(profile, attempt)
		if err != nil {
			c.mu.Lock()
			if c.attempt == attempt {
				c.stopAttemptLocked()
			} else {
				err = context.Canceled
			}
			c.mu.Unlock()
		}
		return err
	}
}

func (c *Controller) connect(profile Profile, attempt *connectionAttempt) error {
	api, err := c.factory(profile)
	if err != nil {
		return err
	}
	if !attempt.local {
		if err := api.VerifyAdmission(attempt.ctx); err != nil {
			api.Close()
			return err
		}
	}
	c.mu.Lock()
	if c.attempt != attempt || attempt.ctx.Err() != nil || c.ctx.Err() != nil {
		c.mu.Unlock()
		api.Close()
		if err := attempt.ctx.Err(); err != nil {
			return err
		}
		return context.Canceled
	}
	c.resetSessionLocked()
	ctx, cancel := context.WithCancel(c.ctx)
	sess := &session{
		ctx: ctx, api: api, cancel: cancel, redact: profile.redact,
		refresh: make(chan struct{}, 1), done: make(chan struct{}),
		ticker: time.NewTicker(defaultRefreshSeconds * time.Second),
	}
	sess.setInterval(c.interval)
	c.session = sess
	c.state.Configured, c.state.Refreshing, c.state.Profile = true, true, profile.Info()
	if attempt.local {
		c.state.DiscoveryMessage = "已发现并连接本机 GAM"
	}
	c.selectionCtx, c.selectionCancel = context.WithCancel(ctx)
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go c.run(ctx, sess, api)
	return nil
}

// Stop leaves the channel open, so manual and post-action refreshes keep using
// the same serial reader even when automatic polling is paused.
func (s *session) setInterval(interval time.Duration) {
	if interval == 0 {
		s.ticker.Stop()
	} else {
		s.ticker.Reset(interval)
	}
}

// SetRefreshSeconds changes the current and future sessions without reconnecting.
func (c *Controller) SetRefreshSeconds(seconds int) error {
	if !ValidRefreshSeconds(seconds) {
		return errors.New("刷新间隔须为 0、2、5、10、30 或 60 秒")
	}
	c.mu.Lock()
	if c.closed || c.ctx.Err() != nil {
		c.mu.Unlock()
		return errors.New("工作台已关闭")
	}
	interval := time.Duration(seconds) * time.Second
	if c.interval == interval && c.state.RefreshSeconds == seconds {
		c.mu.Unlock()
		return nil
	}
	c.interval, c.state.RefreshSeconds = interval, seconds
	if c.session != nil {
		c.session.setInterval(interval)
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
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
	c.resetSessionLocked()
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *Controller) resetSessionLocked() {
	c.stopAttemptLocked()
	if c.session != nil {
		c.session.cancel()
		c.session = nil
	}
	c.closeTerminalLocked()
	c.closeSelectionLocked()
	c.stopTaskOutputLocked()
	c.profileGeneration++
	revision, seconds := c.state.Revision, c.state.RefreshSeconds
	c.state = InitialSnapshot()
	c.state.Revision, c.state.RefreshSeconds = revision, seconds
	c.state.ProfileGeneration = c.profileGeneration
	c.state.SelectionGeneration = c.selectionGeneration
}

func (c *Controller) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.cancel()
	c.stopAttemptLocked()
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
	defer sess.ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		started := time.Now()
		result := api.Read(requestCtx)
		completed := time.Now()
		cancel()
		if ctx.Err() != nil {
			return
		}
		sample := result.pollSample(started, completed)
		if !c.update(sess, func(s *Snapshot) {
			s.Monitor.record(sample)
			// Keep the last error occurrence through later successful polls.
			if result.Status.LastError == "" {
				result.Status.LastError, result.Status.LastErrorAt = s.Status.LastError, s.Status.LastErrorAt
			}
			s.Status = result.Status
			s.Machines, s.MachineError, s.MachinesAt = result.Machines, result.MachineError, result.MachinesAt
			c.reconcileSelectionLocked()
			s.Refreshing = false
		}) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-sess.ticker.C:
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
	if c.state.Terminal.MachineID != "" && c.state.hasMachineList() && !c.terminalAvailableLocked() {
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
	snapshot.Monitor.Samples = slices.Clone(snapshot.Monitor.Samples)
	snapshot.Machines = slices.Clone(snapshot.Machines)
	snapshot.Desktop = snapshot.Desktop.clone()
	snapshot.Mobile = snapshot.Mobile.clone()
	c.cloneWorkflowsLocked(&snapshot)
	if snapshot.Terminal.Outcome.Result != nil {
		result := *snapshot.Terminal.Outcome.Result
		snapshot.Terminal.Outcome.Result = &result
	}
	return snapshot
}

// The adapter timestamps even an empty list. Other API implementations may
// provide an explicit slice without a timestamp. Missing data proves nothing.
func (s *Snapshot) hasMachineList() bool {
	return s.MachineError == "" && (!s.MachinesAt.IsZero() || s.Machines != nil)
}

func (s *Snapshot) hasMachine(id string) bool {
	return slices.ContainsFunc(s.Machines, func(m Machine) bool { return m.ID == id })
}

func (c *Controller) reconcileSelectionLocked() {
	s := &c.state
	if s.hasMachineList() && s.SelectedMachine != "" && !s.hasMachine(s.SelectedMachine) {
		c.selectMachineLocked("")
		// Keep completed removal feedback. If polling won the race, the old
		// generation's callback can no longer finish the busy indicator.
		if s.MachineAction.Busy {
			s.MachineAction = ActionState{Message: "原机器已不在列表中，请刷新核对操作结果"}
		}
		return
	}
	if s.MachineError != "" || s.hasMachineList() {
		c.desktop.checkMachineLocked()
		c.mobile.checkMachineLocked()
	}
}

// SelectMachine ignores clicks from rows that have already disappeared.
func (c *Controller) SelectMachine(id string) {
	c.mu.Lock()
	if c.closed || c.state.SelectedMachine == id || (id != "" && (!c.state.hasMachineList() || !c.state.hasMachine(id))) {
		c.mu.Unlock()
		return
	}
	c.selectMachineLocked(id)
	c.state.MachineAction = ActionState{}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

// Invalidate pending opens and reads before publishing the new target. Only
// local task observation stops, leaving durable jobs and the session index intact.
func (c *Controller) selectMachineLocked(id string) {
	c.closeTerminalLocked()
	c.closeSelectionLocked()
	if c.session != nil {
		c.selectionCtx, c.selectionCancel = context.WithCancel(c.session.ctx)
	}
	c.stopTaskOutputLocked()
	c.state.SelectedMachine = id
	c.state.SelectionGeneration = c.selectionGeneration
	c.state.Files = FilesState{}
	if id != "" {
		c.state.Files = FilesState{MachineID: id, Path: "."}
	}
}
