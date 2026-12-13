package machine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// --- JSON DTOs matching empirically verified wslc 3.0.5 inspect output ---

type wslcVolumeInspect struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Labels     map[string]string `json:"Labels"`
	Mountpoint string            `json:"Mountpoint"`
	Options    map[string]string `json:"Options"`
}

type wslcImageInspect struct {
	ID     string `json:"Id"`
	Os     string `json:"Os"`
	Config *struct {
		Labels  map[string]string   `json:"Labels"`
		Volumes map[string]struct{} `json:"Volumes"`
	} `json:"Config"`
}

type wslcMount struct {
	Type        string `json:"Type"`
	Name        string `json:"Name"`
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	ReadWrite   bool   `json:"ReadWrite"`
}

type wslcContainerInspect struct {
	ID      string            `json:"Id"`
	Name    string            `json:"Name"`
	Image   string            `json:"Image"`
	Created string            `json:"Created"`
	Labels  map[string]string `json:"Labels"`
	Config  *struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	Mounts []wslcMount `json:"Mounts"`
	State  *struct {
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		ExitCode   int    `json:"ExitCode"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
}

// wslcContainerListItem decodes only the container ID from `wslc list --format json`.
// Real wslc 3.0.5 emits NDJSON where `Labels` is a comma-separated string (whose
// values may themselves contain embedded JSON commas), so ownership is always
// verified via full `wslc inspect -f json`.
type wslcContainerListItem struct {
	ID string `json:"ID"`
}

func (c wslcContainerInspect) allLabels() map[string]string {
	if c.Config != nil && len(c.Config.Labels) > 0 {
		return c.Config.Labels
	}
	return c.Labels
}

func decodeSingleJSON[T any](raw []byte, kind string) (T, error) {
	var zero T
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return zero, fmt.Errorf("empty wslc %s inspect output: %w", kind, os.ErrNotExist)
	}
	if trimmed[0] == '[' {
		var items []T
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return zero, fmt.Errorf("decode wslc %s inspect: %w", kind, err)
		}
		if len(items) == 0 {
			return zero, fmt.Errorf("wslc %s not found: %w", kind, os.ErrNotExist)
		}
		return items[0], nil
	}
	var single T
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return zero, fmt.Errorf("decode wslc %s inspect: %w", kind, err)
	}
	return single, nil
}

func formatCPUsFlag(nanoCPUs int64) string {
	whole := nanoCPUs / defaultNanoCPUs
	frac := nanoCPUs % defaultNanoCPUs
	if frac == 0 {
		return strconv.FormatInt(whole, 10)
	}
	fracStr := strings.TrimRight(fmt.Sprintf("%09d", frac), "0")
	return fmt.Sprintf("%d.%s", whole, fracStr)
}

func formatBytesFlag(n int64) string {
	switch {
	case n%(1<<20) == 0:
		return fmt.Sprintf("%dM", n>>20)
	case n%(1<<10) == 0:
		return fmt.Sprintf("%dK", n>>10)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func labelArgs(labels map[string]string) []string {
	args := make([]string, 0, len(labels)*2)
	// Emit in deterministic order (owner first, then scope) for clean testing.
	if v, ok := labels[dockerOwnerLabel]; ok {
		args = append(args, "-l", dockerOwnerLabel+"="+v)
	}
	if v, ok := labels[dockerScopeLabel]; ok {
		args = append(args, "-l", dockerScopeLabel+"="+v)
	}
	return args
}
