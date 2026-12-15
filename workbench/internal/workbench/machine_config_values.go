package workbench

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

const (
	core              = 1_000_000_000
	mib               = 1 << 20
	maxResourceDigits = 40
)

var resourceDecimal = regexp.MustCompile(`^([0-9]+(\.[0-9]+)?|\.[0-9]+)$`)

// A JSON byte count can need 20 fractional MiB digits. Keep each conversion
// exact, including when another field is edited after pasting resource JSON.
func resourceText(value, unit int64) string {
	if value == 0 {
		return ""
	}
	n := big.NewRat(value, unit)
	digits, _ := n.FloatPrec()
	return n.FloatString(digits)
}

func resourceAmount(text string, unit int64) (int64, bool) {
	if len(text) > maxResourceDigits {
		return 0, false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, true
	}
	if !resourceDecimal.MatchString(text) || (unit == 1 && strings.Contains(text, ".")) {
		return 0, false
	}
	n, ok := new(big.Rat).SetString(text)
	if !ok {
		return 0, false
	}
	n.Mul(n, big.NewRat(unit, 1))
	if !n.IsInt() || !n.Num().IsInt64() {
		return 0, false
	}
	return n.Num().Int64(), true
}

type resourceValues struct {
	cpu, memory, pids, tmpfs, shm, network string
}

func (v resourceValues) json() (string, error) {
	limits := map[string]any{}
	for _, field := range []struct {
		key, text, hint string
		unit            int64
	}{
		{"nano_cpus", v.cpu, "CPU 核数须为非负小数，精确到 0.000000001 核", core},
		{"memory", v.memory, "内存", mib},
		{"pids_limit", v.pids, "进程上限须为非负整数，最大为 9223372036854775807", 1},
		{"tmpfs_size", v.tmpfs, "tmpfs", mib},
		{"shm_size", v.shm, "shm", mib},
	} {
		n, ok := resourceAmount(field.text, field.unit)
		if !ok {
			if field.unit == mib {
				return "", fmt.Errorf("%s 须为非负数，换算成字节须为整数且不超过 9223372036854775807", field.hint)
			}
			return "", errors.New(field.hint)
		}
		if n != 0 {
			limits[field.key] = n
		}
	}
	if v.network != "" {
		limits["network_mode"] = v.network
	}
	raw, err := json.Marshal(limits)
	return string(raw), err
}

func parseResourceValues(raw string) (resourceValues, error) {
	c, err := app.ParseMachineResources(raw)
	if err != nil {
		return resourceValues{}, err
	}
	return resourceValues{
		cpu: resourceText(c.NanoCPUs, core), memory: resourceText(c.Memory, mib), pids: resourceText(c.PidsLimit, 1),
		tmpfs: resourceText(c.TmpfsSize, mib), shm: resourceText(c.ShmSize, mib), network: c.NetworkMode,
	}, nil
}
