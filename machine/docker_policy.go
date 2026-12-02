package machine

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/system"
)

const (
	defaultNanoCPUs  int64 = 1_000_000_000
	defaultMemory    int64 = 512 << 20
	defaultPidsLimit int64 = 128
	defaultTmpfsSize int64 = 64 << 20
)

// ContainerConfig selects finite resource limits on a trusted Linux Engine.
// Zero values select safe defaults, never unlimited resources; negative values
// are invalid. Limits depend on the Engine's cgroup support, checked at Create.
// There is no disk quota: the writable private rootfs and persistent workspace
// consume daemon storage without a GAM-enforced size limit. Bounded tmpfs is
// not a disk quota. Callers must manage trusted daemon storage separately.
type ContainerConfig struct {
	Image     string
	Workspace string // name of a GAM-owned Docker volume

	NanoCPUs  int64 // CPU quota in billionths of a CPU; default 1 CPU, minimum 0.01 CPU
	Memory    int64 // RAM bytes; default 512 MiB, minimum 6 MiB; swap is disabled
	PidsLimit int64 // maximum processes/threads, including init and exec; default 128

	// NetworkMode accepts only "none" (the default) or explicit "bridge".
	// Bridge permits ordinary Docker bridge connectivity, including egress and
	// reachable host/LAN services; it is not an egress filter. No ports publish.
	NetworkMode string

	// TmpfsSize bounds /tmp, ShmSize bounds private /dev/shm, in bytes.
	// Each defaults to min(64 MiB, Memory/4), with a minimum of 4 KiB.
	// Their combined sizes must fit Memory; usage is charged to that RAM limit.
	TmpfsSize int64
	ShmSize   int64
}

func normalizeContainerConfig(cfg ContainerConfig) (ContainerConfig, error) {
	if strings.TrimSpace(cfg.Image) == "" {
		return ContainerConfig{}, errors.New("image is required")
	}
	if cfg.NanoCPUs == 0 {
		cfg.NanoCPUs = defaultNanoCPUs
	}
	if cfg.Memory == 0 {
		cfg.Memory = defaultMemory
	}
	if cfg.PidsLimit == 0 {
		cfg.PidsLimit = defaultPidsLimit
	}
	if cfg.NetworkMode == "" {
		cfg.NetworkMode = "none"
	}
	if err := validateContainerLimits(cfg); err != nil {
		return ContainerConfig{}, err
	}
	return normalizeContainerScratch(cfg)
}

func validateContainerLimits(cfg ContainerConfig) error {
	// Engine converts NanoCPUs using a 100,000 us period. Avoid conversion
	// overflow as well as quotas below the kernel's 1,000 us minimum.
	if cfg.NanoCPUs < 10_000_000 || cfg.NanoCPUs > math.MaxInt64/100_000 {
		return errors.New("NanoCPUs must be at least 10000000 and fit the Engine CPU quota conversion")
	}
	if cfg.Memory < 6<<20 {
		return errors.New("Memory must be at least 6 MiB") //nolint:staticcheck // ST1005: Memory names the exported ContainerConfig field; retain the existing SDK validation message.
	}
	if cfg.PidsLimit < 1 {
		return errors.New("PidsLimit must be positive")
	}
	if cfg.NetworkMode != "none" && cfg.NetworkMode != "bridge" {
		return errors.New("NetworkMode must be none or bridge")
	}
	return nil
}

func normalizeContainerScratch(cfg ContainerConfig) (ContainerConfig, error) {
	if cfg.TmpfsSize == 0 {
		cfg.TmpfsSize = min(defaultTmpfsSize, cfg.Memory/4)
	}
	if cfg.ShmSize == 0 {
		cfg.ShmSize = min(defaultTmpfsSize, cfg.Memory/4)
	}
	if cfg.TmpfsSize < 4096 || cfg.ShmSize < 4096 || cfg.ShmSize > cfg.Memory || cfg.TmpfsSize > cfg.Memory-cfg.ShmSize {
		return ContainerConfig{}, errors.New("TmpfsSize and ShmSize must each be at least 4 KiB and together fit Memory")
	}
	return cfg, nil
}

func validateDockerResources(info system.Info, cfg ContainerConfig) error {
	if info.OSType != "linux" {
		return errors.New("machine requires a Linux Docker Engine")
	}
	// Docker may otherwise warn and silently discard unsupported limits.
	if !info.MemoryLimit || !info.SwapLimit || !info.CPUCfsPeriod || !info.CPUCfsQuota || !info.PidsLimit {
		return errors.New("Docker Engine must support memory, swap, CPU quota and PIDs limits")
	}
	if info.NCPU < 1 || cfg.NanoCPUs/defaultNanoCPUs > int64(info.NCPU) ||
		(cfg.NanoCPUs/defaultNanoCPUs == int64(info.NCPU) && cfg.NanoCPUs%defaultNanoCPUs != 0) {
		return fmt.Errorf("NanoCPUs exceeds Docker Engine capacity (%d CPUs)", info.NCPU)
	}
	return nil
}

// containerHostConfig receives only normalized config. No caller-supplied host
// paths, sockets, devices, ports, namespace sharing or security overrides exist.
func containerHostConfig(cfg ContainerConfig) *container.HostConfig {
	initProcess := true
	return &container.HostConfig{
		Resources: container.Resources{
			NanoCPUs: cfg.NanoCPUs, Memory: cfg.Memory, MemorySwap: cfg.Memory, PidsLimit: &cfg.PidsLimit,
		},
		NetworkMode: container.NetworkMode(cfg.NetworkMode),
		Privileged:  false, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"}, Init: &initProcess,
		IpcMode: container.IPCModePrivate, CgroupnsMode: container.CgroupnsModePrivate,
		// UID 0 is retained to write GAM volumes and guest state, but Docker
		// privileged mode is off and all capabilities are dropped. This is not
		// a non-root execution guarantee. Keep the rootfs writable for GAM-07.
		ReadonlyRootfs: false, PublishAllPorts: false,
		Mounts:  []mount.Mount{{Type: mount.TypeVolume, Source: cfg.Workspace, Target: dockerWorkspacePath, VolumeOptions: &mount.VolumeOptions{NoCopy: true}}},
		Tmpfs:   map[string]string{"/tmp": fmt.Sprintf("rw,nosuid,nodev,noexec,size=%d,mode=1777", cfg.TmpfsSize)},
		ShmSize: cfg.ShmSize,
	}
}
