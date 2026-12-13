package app

import (
	"context"
	"errors"
)

func (c *terminalManager) terminalAvailableLocked() bool {
	for _, m := range c.state.Machines {
		if m.ID == c.state.SelectedMachine {
			return m.State == "running" && m.Terminal
		}
	}
	return false
}

func (c *terminalManager) closeTerminalLocked() {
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

func (c *terminalManager) CloseTerminal() {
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
func (c *terminalManager) TerminalCurrent(conn *TerminalConn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed && conn != nil && c.session != nil && c.state.Terminal.Conn == conn
}

func (c *terminalManager) OpenTerminal(cols, rows int) error {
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

func (c *terminalManager) updateTerminal(sess *session, generation uint64, apply func(*TerminalState)) bool {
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
