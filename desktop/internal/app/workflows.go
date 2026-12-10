package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

func (c *Controller) workflowLocked(profile uint64) (*session, WorkflowAPI, error) {
	if c.closed || c.session == nil || c.session.ctx.Err() != nil || c.state.ProfileGeneration != profile {
		return nil, nil, errors.New("连接已变化；请重新选择目标")
	}
	provider, ok := c.session.api.(workflowProvider)
	if !ok {
		return nil, nil, errors.New("此连接未提供管理接口")
	}
	return c.session, provider.Workflows(), nil
}

func (c *Controller) targetLocked(target Target, eligible bool) error {
	if target.Profile != c.state.ProfileGeneration || target.Selection != c.state.SelectionGeneration || target.MachineID != c.state.SelectedMachine {
		return errors.New("机器选择已变化；请重新确认目标")
	}
	for _, m := range c.state.Machines {
		if m.ID == target.MachineID {
			if eligible && !MachineEligible(m) {
				return errors.New("请选择支持工作区操作的运行中机器")
			}
			return nil
		}
	}
	return errors.New("请选择机器并刷新列表")
}

func (c *Controller) changedLocked() Snapshot {
	c.state.Revision++
	return c.snapshotLocked()
}

func (c *Controller) closeSelectionLocked() {
	c.selectionGeneration++
	if c.selectionCancel != nil {
		c.selectionCancel()
		c.selectionCancel = nil
	}
	c.cancelFilesLocked()
}

func (c *Controller) cloneWorkflowsLocked(s *Snapshot) {
	s.Workspaces.Items = slices.Clone(s.Workspaces.Items)
	s.Files.Entries = slices.Clone(s.Files.Entries)
	s.Files.Search.Matches = slices.Clone(s.Files.Search.Matches)
	s.Tasks = slices.Clone(s.Tasks)
	redact := func(text string) string { return text }
	if c.session != nil && c.session.redact != nil {
		redact = c.session.redact
	}
	cleanAction := func(a *ActionState) {
		a.Message, a.Error, a.Details = redact(a.Message), redact(a.Error), redact(a.Details)
	}
	cleanAction(&s.MachineAction)
	cleanAction(&s.Workspaces.Action)
	cleanAction(&s.Files.Action)
	for i := range s.Workspaces.Items {
		s.Workspaces.Items[i].ID = boundedText(redact(s.Workspaces.Items[i].ID), MaxPathBytes)
	}
	s.Files.MachineID, s.Files.Path = redact(s.Files.MachineID), redact(s.Files.Path)
	for i := range s.Files.Entries {
		s.Files.Entries[i].Name = boundedText(redact(s.Files.Entries[i].Name), MaxPathBytes)
		s.Files.Entries[i].Mode = boundedText(redact(s.Files.Entries[i].Mode), 32)
	}
	for i := range s.Files.Search.Matches {
		m := &s.Files.Search.Matches[i]
		m.Path, m.Text = boundedText(redact(m.Path), MaxPathBytes), boundedText(redact(m.Text), 2048)
	}
	s.SelectedTask = redact(s.SelectedTask)
	for i := range s.Tasks {
		t := &s.Tasks[i]
		t.ID, t.MachineID = redact(t.ID), redact(t.MachineID)
		t.Message, t.Error, t.Details = redact(t.Message), redact(t.Error), redact(t.Details)
		t.Stdout, t.Stderr = redact(t.Stdout), redact(t.Stderr)
		r := &t.Receipt
		r.ID, r.MachineID, r.Generation = redact(r.ID), redact(r.MachineID), redact(r.Generation)
		r.State, r.Signal, r.Error = v1.OperationState(redact(string(r.State))), redact(r.Signal), redact(r.Error)
		if r.ExitCode != nil {
			n := *r.ExitCode
			r.ExitCode = &n
		}
	}
}

// Keep server/transport messages out of UI, logs and snapshots. Even error
// codes are mapped to a fixed vocabulary: a server can echo credentials there.
func requestFailure(err error) ActionState {
	a := ActionState{Error: "请求失败；请检查连接并重试", Details: "传输错误；未显示原始响应"}
	var apiErr *client.APIError
	switch {
	case errors.As(err, &apiErr):
		a.Details = fmt.Sprintf("HTTP %d", apiErr.Status)
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			a.Error = "请求被拒绝；请检查令牌和服务端权限策略"
		case http.StatusNotFound:
			a.Error = "目标或接口不存在；请刷新并核对 ID / 路径"
		case http.StatusConflict:
			a.Error = "操作冲突；请重新查询目标或核对原文"
		case http.StatusRequestEntityTooLarge:
			a.Error = "超过服务端大小限制；请缩小文件或请求"
		case http.StatusBadRequest:
			a.Error = "参数不被服务端接受；请核对路径和输入"
		case http.StatusNotImplemented, http.StatusServiceUnavailable:
			a.Error = "服务或能力暂不可用；请检查服务配置"
		}
		if apiErr.Detail.Code == "outcome_unknown" {
			a.Message = "结果未确认；请刷新或查询，勿自动重复写入"
		}
	case errors.Is(err, context.DeadlineExceeded):
		a.Error, a.Details = "请求超时；请检查网络后刷新或查询", "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		a.Error, a.Details = "请求已停止；写入结果请刷新或查询确认", "request_cancelled"
	}
	return a
}

func mutationFailure(err error) ActionState {
	a := requestFailure(err)
	a.Message = "结果未确认；请刷新或查询后决定下一步，不自动重试"
	return a
}

func (c *Controller) ManageMachine(cmd MachineCommand) error {
	c.mu.Lock()
	sess, api, err := c.workflowLocked(cmd.Target.Profile)
	if err == nil && cmd.Kind == "create" && cmd.Target != c.state.Target() {
		err = errors.New("机器选择已变化；请重新打开创建表单")
	}
	if err == nil && cmd.Kind != "create" {
		err = c.targetLocked(cmd.Target, false)
	}
	if err == nil && c.state.MachineAction.Busy {
		err = errors.New("机器操作进行中；请等待或刷新")
	}
	if err == nil {
		err = c.validateMachineActionLocked(cmd)
	}
	if err != nil {
		c.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithTimeout(sess.ctx, 45*time.Second)
	selection := c.selectionGeneration
	c.state.MachineAction = ActionState{Busy: true, Message: "正在请求机器操作…"}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go func() {
		defer cancel()
		message, requestErr := manageMachine(ctx, api, cmd)
		c.update(sess, func(s *Snapshot) {
			if selection != c.selectionGeneration {
				return
			}
			s.MachineAction = ActionState{Message: message}
			if requestErr != nil {
				s.MachineAction = mutationFailure(requestErr)
			}
		})
		// Signal this session only; an obsolete action must not refresh a new profile.
		select {
		case sess.refresh <- struct{}{}:
		default:
		}
	}()
	return nil
}

func (c *Controller) validateMachineActionLocked(cmd MachineCommand) error {
	switch cmd.Kind {
	case "create":
		if err := validateMachineConfig(cmd.Create); err != nil {
			return err
		}
		if !ContainerAvailable(c.state) {
			return errors.New("容器后端能力尚未确定；请先刷新机器和工作区")
		}
	case "start", "stop", "remove":
		for _, m := range c.state.Machines {
			if m.ID == cmd.Target.MachineID && !ContainerMachine(m) {
				return errors.New("服务端不允许管理此机器的生命周期")
			}
		}
	default:
		return errors.New("未知机器操作")
	}
	return nil
}

func manageMachine(ctx context.Context, api WorkflowAPI, cmd MachineCommand) (string, error) {
	message := "机器操作已响应；请以刷新后的状态为准"
	var requestErr error
	switch cmd.Kind {
	case "create":
		var m v1.Machine
		m, requestErr = api.CreateMachine(ctx, cmd.Create)
		if requestErr == nil {
			message = "服务端返回机器 ID：" + boundedText(m.ID, 256) + "；请刷新确认状态"
		}
	case "start":
		requestErr = api.StartMachine(ctx, cmd.Target.MachineID)
	case "stop":
		requestErr = api.StopMachine(ctx, cmd.Target.MachineID)
	case "remove":
		requestErr = api.RemoveMachine(ctx, cmd.Target.MachineID)
	}
	return message, requestErr
}

func (c *Controller) ManageWorkspace(profile uint64, kind, id string) error {
	c.mu.Lock()
	sess, api, err := c.workflowLocked(profile)
	if err == nil && c.state.Workspaces.Action.Busy {
		err = errors.New("工作区请求进行中")
	}
	if err == nil {
		err = c.validateWorkspaceActionLocked(kind, id)
	}
	if err != nil {
		c.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithTimeout(sess.ctx, 30*time.Second)
	c.state.Workspaces.Action = ActionState{Busy: true, Message: "正在请求工作区…"}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go func() {
		defer cancel()
		var items []v1.Workspace
		var requestErr error
		message := "工作区列表已更新"
		switch kind {
		case "list":
			items, requestErr = api.ListWorkspaces(ctx)
			if len(items) > maxRows {
				items = items[:maxRows]
				message = "工作区列表仅显示前 1000 项"
			}
		case "create":
			var w v1.Workspace
			w, requestErr = api.CreateWorkspace(ctx)
			message = "已创建工作区：" + boundedText(w.ID, 256) + "；请刷新列表"
		case "remove":
			requestErr = api.RemoveWorkspace(ctx, id)
			message = "已删除工作区：" + id + "；请刷新列表"
		}
		c.update(sess, func(s *Snapshot) {
			s.Workspaces.Action = ActionState{Message: message}
			if requestErr != nil {
				if kind == "list" {
					s.Workspaces.Action = requestFailure(requestErr)
				} else {
					s.Workspaces.Action = mutationFailure(requestErr)
				}
				return
			}
			if kind == "list" {
				s.Workspaces.Items, s.Workspaces.Loaded = slices.Clone(items), true
			}
		})
	}()
	return nil
}

func (c *Controller) validateWorkspaceActionLocked(kind, id string) error {
	switch kind {
	case "list", "create":
	case "remove":
		found := false
		for _, w := range c.state.Workspaces.Items {
			found = found || (w.ID == id && id != "local" && validID(id))
		}
		if !found {
			return errors.New("请重新选择可删除的容器工作区")
		}
	default:
		return errors.New("未知工作区操作")
	}
	return nil
}
