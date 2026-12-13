package app

import (
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	MaxPathBytes = 4096
	MaxTextBytes = 64 << 10
	MaxArgvBytes = 16 << 10
	maxRows      = 1000
)

// WorkspacePath is independent of the workstation OS. The shared client owns
// URL escaping; percent signs and non-ASCII names remain literal path bytes.
func WorkspacePath(raw string) (string, error) {
	if raw == "" {
		raw = "."
	}
	if len(raw) > MaxPathBytes || !utf8.ValidString(raw) || strings.ContainsAny(raw, "\\:") || strings.ContainsFunc(raw, unicode.IsControl) || strings.HasPrefix(raw, "/") {
		return "", errors.New("路径须为工作区内的相对路径，使用 /，最多 4096 字节")
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", errors.New("路径不可包含 ..；请使用上级目录导航")
		}
	}
	return path.Clean(raw), nil
}

func validID(id string) bool {
	return id != "" && len(id) <= 256 && utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsControl)
}

func ParseCommand(argvJSON, dir string) (v1.OperationRequest, error) {
	var values []any
	if len(argvJSON) > MaxArgvBytes || json.Unmarshal([]byte(argvJSON), &values) != nil || len(values) == 0 || len(values) > 256 {
		return v1.OperationRequest{}, errors.New("argv 须为非空 JSON 字符串数组，最多 256 项 / 16 KiB")
	}
	args := make([]string, len(values))
	for i, value := range values {
		arg, ok := value.(string)
		if !ok || strings.ContainsRune(arg, 0) || (i == 0 && arg == "") {
			return v1.OperationRequest{}, errors.New("argv 每项须为无 NUL 的字符串，程序名不可为空")
		}
		args[i] = arg
	}
	dir, err := WorkspacePath(dir)
	if err != nil {
		return v1.OperationRequest{}, err
	}
	return v1.OperationRequest{Command: v1.Command{Args: args, Dir: dir}}, nil
}

// ParseMachineConfig accepts only the API's resource configuration fields.
// Image/workspace have separate explicit inputs and cannot be overridden here.
func ParseMachineConfig(image, workspace, raw string) (v1.CreateMachine, error) {
	var limits struct {
		NanoCPUs    int64  `json:"nano_cpus"`
		Memory      int64  `json:"memory"`
		PidsLimit   int64  `json:"pids_limit"`
		NetworkMode string `json:"network_mode"`
		TmpfsSize   int64  `json:"tmpfs_size"`
		ShmSize     int64  `json:"shm_size"`
	}
	if raw == "" {
		raw = "{}"
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > MaxArgvBytes || !strings.HasPrefix(strings.TrimSpace(raw), "{") || d.Decode(&limits) != nil || d.Decode(new(any)) != io.EOF {
		return v1.CreateMachine{}, errors.New("资源配置须为 JSON 对象，仅接受 nano_cpus、memory、pids_limit、network_mode、tmpfs_size、shm_size")
	}
	cmd := v1.CreateMachine{Image: image, Workspace: workspace, NanoCPUs: limits.NanoCPUs, Memory: limits.Memory, PidsLimit: limits.PidsLimit, NetworkMode: limits.NetworkMode, TmpfsSize: limits.TmpfsSize, ShmSize: limits.ShmSize}
	return cmd, validateMachineConfig(cmd)
}

func validateMachineConfig(cmd v1.CreateMachine) error {
	if !validID(cmd.Workspace) || cmd.Workspace == "local" || strings.TrimSpace(cmd.Image) == "" || len(cmd.Image) > 512 || strings.ContainsFunc(cmd.Image, unicode.IsControl) {
		return errors.New("请输入服务端允许的镜像和容器工作区 ID")
	}
	if !validMachineCompute(cmd) || cmd.PidsLimit < 0 || cmd.TmpfsSize < 0 || cmd.ShmSize < 0 || (cmd.NetworkMode != "" && cmd.NetworkMode != "none" && cmd.NetworkMode != "bridge") {
		return errors.New("资源限制无效；零值使用服务端有限默认值，network_mode 仅支持 none / bridge")
	}
	return nil
}

// ContainerAvailable is evidence from this connection, not a Docker health
// probe. An empty machine list cannot establish whether Docker is configured.
func ContainerAvailable(s Snapshot) bool {
	if !s.Configured {
		return false
	}
	if s.MachineError == "" {
		for _, m := range s.Machines {
			if ContainerMachine(m) {
				return true
			}
		}
	}
	if s.Workspaces.Loaded && s.Workspaces.Action.Error == "" {
		for _, w := range s.Workspaces.Items {
			if w.ID != "local" {
				return true
			}
		}
	}
	return false
}

func boundedText(text string, n int) string {
	text = strings.ToValidUTF8(text, "�")
	if len(text) <= n {
		return text
	}
	text = text[:n]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}

func validMachineCompute(cmd v1.CreateMachine) bool {
	if cmd.NanoCPUs < 0 || (cmd.NanoCPUs > 0 && (cmd.NanoCPUs < 10_000_000 || cmd.NanoCPUs > 92_233_720_368_547)) || cmd.Memory < 0 || (cmd.Memory > 0 && cmd.Memory < 6<<20) {
		return false
	}
	return true
}
