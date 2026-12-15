package app

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// ParseMachineResources validates a draft without requiring an image or
// workspace. Those fields stay empty and cannot be supplied through JSON.
func ParseMachineResources(raw string) (v1.CreateMachine, error) {
	var c v1.CreateMachine
	if len(raw) > MaxArgvBytes {
		return c, errors.New("资源 JSON 最多 16 KiB")
	}
	if raw != "" {
		if err := decodeMachineResources(raw, &c); err != nil {
			return v1.CreateMachine{}, err
		}
	}
	return c, validateMachineResources(c)
}

// Consume each exact field name once. Decoding directly into a struct would
// accept case variants, merge duplicate keys and silently ignore nulls.
func decodeMachineResources(raw string, c *v1.CreateMachine) error {
	fields := map[string]any{
		"nano_cpus": &c.NanoCPUs, "memory": &c.Memory, "pids_limit": &c.PidsLimit,
		"network_mode": &c.NetworkMode, "tmpfs_size": &c.TmpfsSize, "shm_size": &c.ShmSize,
	}
	invalid := errors.New("资源配置须为 JSON 对象，仅接受 nano_cpus、memory、pids_limit、network_mode、tmpfs_size、shm_size")
	d := json.NewDecoder(strings.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return invalid
	}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return invalid
		}
		var value *json.RawMessage
		if d.Decode(&value) != nil {
			return invalid
		}
		if fields[key] == nil || value == nil {
			return errors.New("资源 JSON 仅接受已知的小写字段，不能重复或填 null")
		}
		if json.Unmarshal(*value, fields[key]) != nil {
			return errors.New("network_mode 须为字符串，其余资源值须为 64 位整数")
		}
		delete(fields, key)
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return invalid
	}
	if _, err := d.Token(); err != io.EOF {
		return invalid
	}
	return nil
}

// ParseMachineConfig adds the two explicit identity fields to a resource draft.
func ParseMachineConfig(image, workspace, raw string) (v1.CreateMachine, error) {
	c, err := ParseMachineResources(raw)
	if err != nil {
		return v1.CreateMachine{}, err
	}
	c.Image, c.Workspace = image, workspace
	return c, validateMachineIdentity(c)
}

// The controller also accepts typed commands that bypass JSON parsing.
func validateMachineConfig(c v1.CreateMachine) error {
	if err := validateMachineIdentity(c); err != nil {
		return err
	}
	return validateMachineResources(c)
}

func validateMachineIdentity(c v1.CreateMachine) error {
	if !validID(c.Workspace) || c.Workspace == "local" || strings.TrimSpace(c.Image) == "" || len(c.Image) > 512 || strings.ContainsFunc(c.Image, unicode.IsControl) {
		return errors.New("请输入服务端允许的镜像和容器工作区 ID")
	}
	return nil
}

func validateMachineResources(c v1.CreateMachine) error {
	switch {
	case c.NanoCPUs != 0 && (c.NanoCPUs < 10_000_000 || c.NanoCPUs > 92_233_720_368_547):
		return errors.New("CPU 须为 0.01 至 92233.720368547 核，或填 0 使用默认值")
	case c.Memory != 0 && c.Memory < 6<<20:
		return errors.New("内存至少为 6 MiB，或填 0 使用默认值")
	case c.PidsLimit < 0:
		return errors.New("进程上限须为非负整数")
	case c.NetworkMode != "" && c.NetworkMode != "none" && c.NetworkMode != "bridge":
		return errors.New("network_mode 仅支持 none / bridge 或留空")
	}
	return validateMachineScratch(c)
}

func validateMachineScratch(c v1.CreateMachine) error {
	if c.TmpfsSize == 0 && c.ShmSize == 0 {
		return nil
	}
	// Mirror machine/docker_policy.go only to check combined scratch space
	// when a limit is omitted. The request keeps zeros for server defaults.
	memory := cmp.Or(c.Memory, 512<<20)
	defaultSize := min(64<<20, memory/4)
	tmpfs, shm := cmp.Or(c.TmpfsSize, defaultSize), cmp.Or(c.ShmSize, defaultSize)
	if tmpfs < 4096 || shm < 4096 {
		return errors.New("tmpfs 和 shm 各至少 4 KiB，或填 0 使用默认值")
	}
	if tmpfs > memory-shm {
		if c.Memory != 0 && c.TmpfsSize != 0 && c.ShmSize != 0 {
			return errors.New("tmpfs 和 shm 合计不能超过内存")
		}
		return errors.New("tmpfs 和 shm 合计不能超过内存。默认内存按 512 MiB 估算，两项默认各取内存的 1/4，最多 64 MiB")
	}
	return nil
}
