package app

import (
	"context"
	"errors"
	"slices"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (c *workflowRunner) ManageMachine(cmd MachineCommand) error {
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

func (c *workflowRunner) validateMachineActionLocked(cmd MachineCommand) error {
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

func (c *workflowRunner) ManageWorkspace(profile uint64, kind, id string) error {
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

func (c *workflowRunner) validateWorkspaceActionLocked(kind, id string) error {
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
