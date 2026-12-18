package app

// Public UI bindings are thin coordinator methods. Domain work runs through
// the controller-owned service that holds its cancellation and generation state.
func (c *Controller) SubmitTask(target Target, argv, cwd string) (string, error) {
	return c.tasks.SubmitTask(target, argv, cwd)
}

func (c *Controller) TrackTask(target Target, id string) error {
	return c.tasks.TrackTask(target, id)
}

func (c *Controller) SelectTask(key string) {
	c.tasks.SelectTask(key)
}

func (c *Controller) ManageTask(profile uint64, key, kind string) error {
	return c.tasks.ManageTask(profile, key, kind)
}

func (c *Controller) StopTaskOutput() {
	c.tasks.StopTaskOutput()
}

func (c *Controller) CancelFiles() {
	c.files.CancelFiles()
}

func (c *Controller) BrowseFiles(target Target, name string) error {
	return c.files.BrowseFiles(target, name)
}

func (c *Controller) OperateFile(cmd FileCommand) error {
	return c.files.OperateFile(cmd)
}

func (c *Controller) ManageDesktop(cmd DesktopCommand, authorization string) error {
	return c.desktop.submit(cmd, authorization, nil)
}

func (c *Controller) ApplyDesktop(cmd DesktopCommand, input DesktopInput) error {
	cmd.Kind = "action"
	return c.desktop.submit(cmd, "", &input)
}

func (c *Controller) HideDesktop() {
	c.desktop.hide()
}

func (c *Controller) ManageMobile(cmd MobileCommand, authorization string) error {
	return c.mobile.submit(cmd, authorization, nil)
}

func (c *Controller) ApplyMobile(cmd MobileCommand, input MobileInput) error {
	cmd.Kind = "action"
	return c.mobile.submit(cmd, "", &input)
}

func (c *Controller) HideMobile() {
	c.mobile.hide()
}

func (c *Controller) ManageMachine(cmd MachineCommand) error {
	return c.workflows.ManageMachine(cmd)
}

func (c *Controller) ManageWorkspace(profile uint64, kind, id string) error {
	return c.workflows.ManageWorkspace(profile, kind, id)
}

func (c *Controller) CloseTerminal() {
	c.terminal.CloseTerminal()
}

func (c *Controller) TerminalCurrent(conn *TerminalConn) bool {
	return c.terminal.TerminalCurrent(conn)
}

func (c *Controller) OpenTerminal(cols, rows int) error {
	return c.terminal.OpenTerminal(cols, rows)
}

func (c *Controller) stopTaskOutputLocked() {
	c.tasks.stopTaskOutputLocked()
}

func (c *Controller) cancelFilesLocked() {
	c.files.cancelFilesLocked()
}

func (c *Controller) closeTerminalLocked() {
	c.terminal.closeTerminalLocked()
}

func (c *Controller) terminalAvailableLocked() bool {
	return c.terminal.terminalAvailableLocked()
}
