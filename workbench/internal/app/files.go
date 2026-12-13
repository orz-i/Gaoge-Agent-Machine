package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const maxVisibleEntries = 1000

// RemotePath uses portable workspace-relative slash paths. Reject traversal,
// drives/ADS, UNC and control characters before any request is submitted.
func RemotePath(name string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	if name == "" {
		name = "."
	}
	if len(name) > 4096 || !utf8.ValidString(name) || strings.HasPrefix(name, "/") || strings.Contains(name, ":") || strings.ContainsFunc(name, unicode.IsControl) {
		return "", errors.New("路径须相对工作区；不可包含盘符、控制字符或绝对路径")
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", errors.New("路径不可包含 ..；请用上一级按钮导航")
		}
	}
	return path.Clean(name), nil
}

func JoinRemotePath(parent, entry string) (string, error) {
	if entry == "" || entry == "." || entry == ".." || strings.ContainsAny(entry, `/\`) {
		return "", errors.New("目录项名称不适合安全导航；请手动核对路径")
	}
	base, err := RemotePath(parent)
	if err != nil {
		return "", err
	}
	return RemotePath(path.Join(base, entry))
}

func (c *fileManager) cancelFilesLocked() {
	c.fileGeneration++
	if c.fileCancel != nil {
		c.fileCancel()
		c.fileCancel = nil
	}
}

func (c *fileManager) CancelFiles() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	active := c.fileCancel != nil || c.state.Files.Action.Busy
	c.cancelFilesLocked()
	if !active {
		c.mu.Unlock()
		return
	}
	c.state.Files.Action = ActionState{Message: "请求已停止；写入结果可能未确认，请刷新核对"}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *fileManager) beginFiles(target Target, message string) (*session, WorkflowAPI, context.Context, uint64, error) {
	c.mu.Lock()
	sess, api, err := c.workflowLocked(target.Profile)
	if err == nil {
		err = c.targetLocked(target, true)
	}
	if err == nil && c.state.Files.Action.Busy {
		err = errors.New("文件请求进行中；请等待或停止请求")
	}
	if err != nil {
		c.mu.Unlock()
		return nil, nil, nil, 0, err
	}
	c.cancelFilesLocked()
	ctx, cancel := context.WithTimeout(c.selectionCtx, 10*time.Minute)
	c.fileCancel = cancel
	generation := c.fileGeneration
	c.state.Files.Action = ActionState{Busy: true, Message: message}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return sess, api, ctx, generation, nil
}

func (c *fileManager) finishFiles(sess *session, generation uint64, apply func(*FilesState)) {
	c.mu.Lock()
	if c.closed || c.session != sess || c.fileGeneration != generation {
		c.mu.Unlock()
		return
	}
	if c.fileCancel != nil {
		c.fileCancel()
		c.fileCancel = nil
	}
	apply(&c.state.Files)
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *fileManager) BrowseFiles(target Target, name string) error {
	name, err := RemotePath(name)
	if err != nil {
		return err
	}
	sess, api, ctx, generation, err := c.beginFiles(target, "正在读取目录…")
	if err != nil {
		return err
	}
	go func() {
		items, requestErr := api.List(ctx, target.MachineID, name)
		c.finishFiles(sess, generation, func(s *FilesState) {
			s.Action = ActionState{Message: "目录已更新"}
			if requestErr != nil {
				s.Action = requestFailure(requestErr)
				return
			}
			s.Path, s.Loaded = name, true
			s.ListLimited = len(items) > maxVisibleEntries
			s.Entries = slices.Clone(items[:min(len(items), maxVisibleEntries)])
		})
	}()
	return nil
}

func (c *fileManager) OperateFile(cmd FileCommand) error {
	cmd, err := validateFileCommand(cmd)
	if err != nil {
		return err
	}
	sess, api, ctx, generation, err := c.beginFiles(cmd.Target, "正在执行文件请求…（不显示估算百分比）")
	if err != nil {
		return err
	}
	go func() {
		message, search, requestErr := operateFile(ctx, api, cmd)
		c.finishFiles(sess, generation, func(s *FilesState) {
			s.Action = ActionState{Message: message}
			if requestErr != nil {
				s.Action = requestFailure(requestErr)
				if cmd.Kind != "search" && cmd.Kind != "download" {
					s.Action = mutationFailure(requestErr)
				}
				return
			}
			if cmd.Kind == "search" {
				// The server caps search at 200. Keep the requested 100 in UI
				// even if an incompatible server returns more.
				search.Truncated = search.Truncated || len(search.Matches) > 100
				search.Matches = slices.Clone(search.Matches[:min(len(search.Matches), 100)])
				s.Search, s.SearchLoaded = search, true
			}
		})
	}()
	return nil
}

func validateFileCommand(cmd FileCommand) (FileCommand, error) {
	var err error
	cmd.Path, err = RemotePath(cmd.Path)
	if err != nil {
		return cmd, err
	}
	switch cmd.Kind {
	case "mkdir", "remove", "upload", "download", "patch":
		if cmd.Path == "." {
			return cmd, errors.New("此操作不可指向工作区根目录")
		}
	case "search":
		if err := validateFileSearch(&cmd.Search, cmd.Path); err != nil {
			return cmd, err
		}
	default:
		return cmd, errors.New("未知文件操作")
	}
	if cmd.Kind == "patch" {
		if err := validateFilePatch(&cmd.Patch, cmd.Path); err != nil {
			return cmd, err
		}
	}
	if (cmd.Kind == "upload" || cmd.Kind == "download") && (len(cmd.LocalPath) > MaxPathBytes || !filepath.IsAbs(cmd.LocalPath) || strings.ContainsRune(cmd.LocalPath, 0)) {
		return cmd, errors.New("请选择本机文件的绝对路径")
	}
	return cmd, nil
}

func validateFileSearch(request *v1.SearchFilesRequest, name string) error {
	if !utf8.ValidString(request.Query) || utf8.RuneCountInString(request.Query) < 1 || utf8.RuneCountInString(request.Query) > 256 {
		return errors.New("搜索内容须为 1–256 个字符")
	}
	if _, err := path.Match(request.Glob, ""); err != nil {
		return errors.New("请核对 glob 语法")
	}
	if len(request.Glob) > 512 || strings.ContainsRune(request.Query+request.Glob, 0) {
		return errors.New("glob 最多 512 字节；搜索输入不可包含 NUL")
	}
	request.Path, request.MaxResults = name, 100
	return nil
}

func validateFilePatch(request *v1.PatchFileRequest, name string) error {
	if request.OldText == "" || strings.ContainsRune(request.OldText+request.NewText, 0) || len(request.OldText) > MaxTextBytes || len(request.NewText) > MaxTextBytes {
		return errors.New("补丁原文不可为空；每段上限 64 KiB 且不可含 NUL")
	}
	request.Path = name
	return nil
}

func operateFile(ctx context.Context, api WorkflowAPI, cmd FileCommand) (string, v1.SearchFilesResponse, error) {
	message := "文件操作已响应；请刷新目录核对"
	var requestErr error
	var search v1.SearchFilesResponse
	switch cmd.Kind {
	case "mkdir":
		requestErr = api.MkdirAll(ctx, cmd.Target.MachineID, cmd.Path)
	case "remove":
		requestErr = api.RemoveFile(ctx, cmd.Target.MachineID, cmd.Path)
	case "patch":
		var result v1.PatchFileResponse
		result, requestErr = api.PatchFile(ctx, cmd.Target.MachineID, cmd.Patch)
		message = fmt.Sprintf("补丁已响应：替换 %d 处，结果 %d 字节；请刷新核对", result.Replacements, result.Bytes)
	case "search":
		search, requestErr = api.SearchFiles(ctx, cmd.Target.MachineID, cmd.Search)
		message = fmt.Sprintf("搜索返回 %d 条匹配", len(search.Matches))
	case "upload":
		var n int64
		n, requestErr = uploadFile(ctx, api, cmd)
		message = fmt.Sprintf("服务端确认上传 %d 字节", n)
	case "download":
		var n int64
		n, requestErr = downloadFile(ctx, api, cmd)
		message = fmt.Sprintf("已保存下载 %d 字节", n)
	}
	return message, search, requestErr
}

func uploadFile(ctx context.Context, api WorkflowAPI, cmd FileCommand) (n int64, err error) {
	f, err := os.Open(cmd.LocalPath)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("upload source must be a regular file")
	}
	// Stream from disk. The server owns its configured limit; no entire-file
	// buffer or guessed server capability is used here.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return api.Upload(ctx, cmd.Target.MachineID, cmd.Path, f)
}

func downloadFile(ctx context.Context, api WorkflowAPI, cmd FileCommand) (n int64, err error) {
	// A failed download never truncates an existing destination. Publish only
	// after the authenticated client has checked EOF and the Gam-Error trailer.
	f, err := os.CreateTemp(filepath.Dir(cmd.LocalPath), ".gam-download-*")
	if err != nil {
		return 0, err
	}
	closed := false
	defer func() {
		if !closed {
			err = errors.Join(err, f.Close())
		}
		if removeErr := os.Remove(f.Name()); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	n, err = api.Download(ctx, cmd.Target.MachineID, cmd.Path, f)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	closed = true
	if err == nil {
		err = os.Rename(f.Name(), cmd.LocalPath)
	}
	return n, err
}
