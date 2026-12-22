package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	maxSessionTasks = 200
	maxTaskText     = 128 << 10 // a tail per stream, not a full output archive
	taskChunkSize   = 32 << 10
)

var taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func ParseTaskCommand(argv, cwd string) (v1.Command, error) {
	req, err := ParseCommand(argv, cwd)
	if err != nil {
		return v1.Command{}, err
	}
	return req.Commands[0], nil
}

func (c *taskRunner) taskLocked(key string) *Task {
	for i := range c.state.Tasks {
		if c.state.Tasks[i].Key() == key {
			return &c.state.Tasks[i]
		}
	}
	return nil
}

func (c *taskRunner) SubmitTask(target Target, argv, cwd string) (string, error) {
	command, err := ParseTaskCommand(argv, cwd)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	sess, api, err := c.workflowLocked(target.Profile)
	if err == nil {
		err = c.targetLocked(target, true)
	}
	if err == nil && len(c.state.Tasks) >= maxSessionTasks {
		err = errors.New("本次会话任务索引已达 200 条；请保留 ID，使用已有任务查询")
	}
	if err == nil {
		for _, existing := range c.state.Tasks {
			if existing.MachineID == target.MachineID && existing.Busy && existing.Unconfirmed {
				err = errors.New("此机器的提交请求尚未响应；请等待后查询原 ID")
				break
			}
		}
	}
	if err != nil {
		c.mu.Unlock()
		return "", err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		c.mu.Unlock()
		return "", errors.New("无法生成唯一任务 ID；尚未提交")
	}
	// Generate and record exactly once, before the sole PUT attempt. Transport
	// failure never causes replay, even if the server may have accepted it.
	id := "workbench-" + hex.EncodeToString(random[:])
	task := Task{
		ID: id, MachineID: target.MachineID, Busy: true, Unconfirmed: true,
		Message: "正在提交；任务 ID 已分配", Receipt: v1.OperationReceipt{ID: id, State: v1.OperationUnknown},
	}
	c.stopTaskOutputLocked()
	c.state.Tasks = append(c.state.Tasks, task)
	c.state.SelectedTask = task.Key()
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go func() {
		ctx, cancel := context.WithTimeout(sess.ctx, 20*time.Second)
		defer cancel()
		receipt, requestErr := api.SubmitOperation(ctx, target.MachineID, id, v1.OperationRequest{Commands: []v1.Command{command}})
		c.updateTask(sess, task.Key(), func(t *Task) {
			t.Busy = false
			accepted := applyReceipt(t, receipt)
			t.Message = "提交已响应；可查询状态或恢复输出"
			if requestErr != nil || !accepted {
				taskFailure(t, requestErr)
			}
		})
	}()
	return id, nil
}

func (c *taskRunner) TrackTask(target Target, id string) error {
	if !taskIDPattern.MatchString(id) {
		return errors.New("任务 ID 须为 1–128 位字母、数字、下划线或连字符，首位为字母或数字")
	}
	c.mu.Lock()
	_, _, err := c.workflowLocked(target.Profile)
	if err == nil {
		err = c.targetLocked(target, false)
	}
	key := target.MachineID + "/" + id
	if err == nil && c.taskLocked(key) == nil {
		if len(c.state.Tasks) >= maxSessionTasks {
			err = errors.New("本次会话任务索引已达 200 条")
		} else {
			c.state.Tasks = append(c.state.Tasks, Task{
				ID: id, MachineID: target.MachineID, Unconfirmed: true,
				Receipt: v1.OperationReceipt{ID: id, State: v1.OperationUnknown},
			})
		}
	}
	if err != nil {
		c.mu.Unlock()
		return err
	}
	c.stopTaskOutputLocked()
	c.state.SelectedTask = key
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return c.ManageTask(target.Profile, key, "query")
}

func (c *taskRunner) SelectTask(key string) {
	c.mu.Lock()
	if c.closed || c.state.SelectedTask == key || (key != "" && c.taskLocked(key) == nil) {
		c.mu.Unlock()
		return
	}
	c.stopTaskOutputLocked()
	c.state.SelectedTask = key
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *taskRunner) updateTask(sess *session, key string, apply func(*Task)) bool {
	c.mu.Lock()
	if c.closed || c.session != sess {
		c.mu.Unlock()
		return false
	}
	t := c.taskLocked(key)
	if t == nil {
		c.mu.Unlock()
		return false
	}
	apply(t)
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return true
}

func taskReceiptMatches(t *Task, r v1.OperationReceipt) bool {
	if r.ID != t.ID || (t.Receipt.Generation != "" && r.Generation != t.Receipt.Generation) {
		return false
	}
	if t.Receipt.MachineID != "" {
		return r.MachineID == t.Receipt.MachineID
	}
	if r.MachineID == "" || r.MachineID == t.MachineID {
		return true
	}
	// The authenticated local route returns a workspace identity as both
	// MachineID and Generation, not the routing alias. Bind the first such
	// receipt, then require its exact identity above on every later response.
	// Workspace identities contain host paths and can exceed 128 bytes.
	return t.MachineID == "local" && r.MachineID == r.Generation
}

func applyReceipt(t *Task, r v1.OperationReceipt) bool {
	if !taskReceiptMatches(t, r) {
		return false
	}
	if r.ExitCode != nil {
		n := *r.ExitCode
		r.ExitCode = &n
	}
	// Receipt errors are server prose and may echo credentials or command
	// input. Keep them out of presentation, just like HTTP error bodies.
	if r.Error != "" {
		r.Error = "服务端报告任务错误；详情请在服务端查看"
	}
	r.Signal = boundedText(r.Signal, 64)
	switch r.State {
	case v1.OperationAccepted, v1.OperationRunning, v1.OperationSucceeded, v1.OperationFailed, v1.OperationCancelled, v1.OperationUnknown:
	default:
		r.State = v1.OperationUnknown
	}
	cancelPending := t.CancelPending
	if t.Receipt.Terminal() {
		return true // a stale response cannot change an observed exit
	}
	t.Receipt = r
	t.Unconfirmed = r.State != v1.OperationAccepted && r.State != v1.OperationRunning && !r.Terminal()
	if r.Terminal() {
		t.CancelPending = false
	} else if cancelPending {
		t.CancelPending = true
	}
	t.Error, t.Details = "", ""
	return true
}

func taskFailure(t *Task, err error) {
	failure := requestFailure(err)
	t.Error, t.Details = failure.Error, failure.Details
	if err == nil {
		t.Error, t.Details = "任务响应不匹配；请核对机器 / ID / 服务端代次后重试查询", "invalid_receipt"
	}
	if !t.Receipt.Terminal() {
		t.Unconfirmed = true
	}
	t.Message = "结果未确认；请重试查询，不自动重新提交或取消"
}

func (c *taskRunner) ManageTask(profile uint64, key, kind string) error {
	c.mu.Lock()
	sess, api, err := c.workflowLocked(profile)
	t := c.taskLocked(key)
	if err == nil {
		err = c.validateTaskActionLocked(t, key, kind)
	}
	if err != nil {
		c.mu.Unlock()
		return err
	}
	// No overlapping receipt query/cancel and SSE writer for the same task.
	// Never retain a pointer into the task slice across the unlock.
	if c.state.SelectedTask == key {
		c.stopTaskOutputLocked()
	}
	mid, id := t.MachineID, t.ID
	if kind == "output" {
		ctx, cancel := context.WithCancel(sess.ctx)
		c.watchCancel = cancel
		generation := c.watchGeneration
		t.Streaming, t.Error, t.Details = true, "", ""
		t.Message = "正在查询并恢复输出…"
		stdout, stderr := t.StdoutOffset, t.StderrOffset
		snapshot := c.changedLocked()
		c.mu.Unlock()
		c.publish(snapshot)
		go func() {
			defer cancel()
			c.followTask(ctx, sess, api, key, mid, id, generation, stdout, stderr)
		}()
		return nil
	}
	previousCancelPending := t.CancelPending
	t.Busy, t.Error, t.Details = true, "", ""
	t.Message = "正在查询任务…"
	if kind == "cancel" {
		t.CancelPending = true
		t.Message = "正在取消；最终结果需由服务端确认"
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	go func() {
		ctx, cancel := context.WithTimeout(sess.ctx, 15*time.Second)
		defer cancel()
		var receipt v1.OperationReceipt
		var requestErr error
		if kind == "cancel" {
			receipt, requestErr = api.CancelOperation(ctx, mid, id)
		} else {
			receipt, requestErr = api.QueryOperation(ctx, mid, id)
		}
		c.updateTask(sess, key, func(t *Task) {
			t.Busy = false
			accepted := applyReceipt(t, receipt)
			t.Message = "任务状态已更新"
			if requestErr != nil || !accepted {
				taskFailure(t, requestErr)
				if kind == "cancel" {
					// A failed cancel is unconfirmed; an earlier acknowledgement
					// remains pending until we observe a terminal receipt.
					t.CancelPending = previousCancelPending && !t.Receipt.Terminal()
				}
			} else if kind == "cancel" && !t.Receipt.Terminal() {
				t.Message = "已请求取消；尚未观察到结束，请重试查询确认"
			}
		})
	}()
	return nil
}

func (c *taskRunner) validateTaskActionLocked(t *Task, key, kind string) error {
	if t == nil {
		return errors.New("请选择本次会话中的任务")
	}
	if t.Busy {
		return errors.New("此任务请求进行中；请等待")
	}
	switch kind {
	case "query":
	case "cancel":
		if t.Receipt.Terminal() {
			return errors.New("已观察到最终结果，无需取消")
		}
	case "output":
		if c.state.SelectedTask != key {
			return errors.New("任务选择已变化；请重新选择")
		}
	default:
		return errors.New("未知任务操作")
	}
	return nil
}

func (c *taskRunner) stopTaskOutputLocked() {
	c.watchGeneration++
	if c.watchCancel != nil {
		c.watchCancel()
		c.watchCancel = nil
	}
	for i := range c.state.Tasks {
		if c.state.Tasks[i].Streaming {
			c.state.Tasks[i].Streaming = false
			c.state.Tasks[i].Message = "已停止观察输出；服务端任务未被取消，可恢复输出"
		}
	}
}

func (c *taskRunner) StopTaskOutput() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.stopTaskOutputLocked()
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *taskRunner) updateWatch(sess *session, key string, generation uint64, apply func(*Task)) bool {
	c.mu.Lock()
	if c.closed || c.session != sess || c.watchGeneration != generation || c.state.SelectedTask != key {
		c.mu.Unlock()
		return false
	}
	t := c.taskLocked(key)
	if t == nil {
		c.mu.Unlock()
		return false
	}
	apply(t)
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return true
}

var errInvalidOutputOffset = errors.New("invalid output offset")

func validOutputChunk(offset int64, chunk v1.OutputChunk) bool {
	return len(chunk.Data) <= taskChunkSize && chunk.NextOffset >= offset && chunk.NextOffset-offset == int64(len(chunk.Data))
}

func appendOutput(t *Task, stream string, chunk v1.OutputChunk) bool {
	text, offset := &t.Stdout, &t.StdoutOffset
	if stream == "stderr" {
		text, offset = &t.Stderr, &t.StderrOffset
	} else if stream != "stdout" {
		return false
	}
	if !validOutputChunk(*offset, chunk) {
		return false // never skip bytes or advance a cursor not actually consumed
	}
	*text += string(chunk.Data)
	if len(*text) > maxTaskText {
		*text = (*text)[len(*text)-maxTaskText:]
		t.OutputTrimmed = true
	}
	*offset = chunk.NextOffset
	return true
}

// Read one range per stream. A bad response must interrupt its peer immediately,
// but that peer's context.Canceled must not hide the original failure.
func readTaskOutput(ctx context.Context, api WorkflowAPI, mid, id string, stdoutOffset, stderrOffset int64) (stdout, stderr *v1.OutputChunk, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ctx, fail := context.WithCancelCause(ctx)
	defer fail(nil)
	read := func(stream string, offset int64) *v1.OutputChunk {
		chunk, err := api.ReadOutput(ctx, mid, id, stream, offset, taskChunkSize)
		if err == nil && !validOutputChunk(offset, chunk) {
			err = errInvalidOutputOffset
		}
		if err != nil {
			fail(err)
			return nil
		}
		return &chunk
	}
	var reads sync.WaitGroup
	reads.Go(func() { stderr = read("stderr", stderrOffset) })
	stdout = read("stdout", stdoutOffset)
	reads.Wait()
	return stdout, stderr, context.Cause(ctx)
}

// Consume in cursor order. A successful stdout still counts if stderr failed,
// but stderr cannot advance past a failed stdout.
func appendInitialOutput(t *Task, stdout, stderr *v1.OutputChunk, readErr error) error {
	if stdout != nil && !appendOutput(t, "stdout", *stdout) {
		return errInvalidOutputOffset
	}
	if readErr != nil {
		return readErr
	}
	if !appendOutput(t, "stderr", *stderr) {
		return errInvalidOutputOffset
	}
	return nil
}

func finishTaskOutput(t *Task, err error) {
	t.Streaming = false
	if err != nil {
		taskFailure(t, err)
		t.Message = "输出连接已断开；请查询或恢复输出（未取消任务）"
	} else {
		t.Message = "输出观察已结束；可重试查询或恢复输出"
	}
}

func (c *taskRunner) followTask(ctx context.Context, sess *session, api WorkflowAPI, key, mid, id string, generation uint64, stdoutOffset, stderrOffset int64) {
	queryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	receipt, err := api.QueryOperation(queryCtx, mid, id)
	cancel()
	if !c.updateWatch(sess, key, generation, func(t *Task) {
		if !applyReceipt(t, receipt) && err == nil {
			err = errors.New("invalid receipt")
		}
		if err != nil {
			finishTaskOutput(t, err)
		}
	}) || err != nil {
		return
	}

	// Publish both ranges and any final state in one snapshot.
	stdout, stderr, readErr := readTaskOutput(ctx, api, mid, id, stdoutOffset, stderrOffset)
	var follow bool
	if !c.updateWatch(sess, key, generation, func(t *Task) {
		err := appendInitialOutput(t, stdout, stderr, readErr)
		if err != nil || t.Receipt.Terminal() && stdout.Complete && stderr.Complete {
			finishTaskOutput(t, err)
			return
		}
		follow = true
	}) || !follow {
		return
	}
	err = c.followTaskEvents(ctx, sess, api, key, mid, id, generation, stdout.NextOffset, stderr.NextOffset)
	c.updateWatch(sess, key, generation, func(t *Task) { finishTaskOutput(t, err) })
}

func (c *taskRunner) followTaskEvents(ctx context.Context, sess *session, api WorkflowAPI, key, mid, id string, generation uint64, stdout, stderr int64) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	stream, err := api.Events(ctx, mid, id, stdout, stderr)
	if err != nil {
		return err
	}
	var once sync.Once
	var closeErr error
	closeStream := func() { once.Do(func() { closeErr = stream.Close() }) }
	defer func() {
		closeStream()
		err = errors.Join(err, closeErr)
	}()
	stopClose := context.AfterFunc(ctx, closeStream)
	defer stopClose()
	for {
		event, nextErr := stream.Next()
		if nextErr != nil {
			return nextErr
		}
		if event.Error != nil {
			return errors.New("server output error")
		}
		accepted, terminal := true, false
		if !c.updateWatch(sess, key, generation, func(t *Task) {
			if event.Receipt != nil {
				accepted = applyReceipt(t, *event.Receipt)
				terminal = event.Receipt.Terminal() || event.Receipt.State == v1.OperationUnknown
			}
			if accepted && event.Chunk != nil {
				accepted = appendOutput(t, event.Stream, *event.Chunk)
			}
			t.Message = "正在接收输出；可停止观察而不取消任务"
		}) {
			return nil
		}
		if !accepted {
			return io.ErrUnexpectedEOF
		}
		if terminal {
			return nil
		}
	}
}
