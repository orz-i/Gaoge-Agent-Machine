package daemon

import "strconv"

// RuntimeOptions is the durable, non-secret subset of the service settings.
// Pairing credentials, management tokens and callbacks live only in the CLI.
type RuntimeOptions struct {
	LocalListen                string
	AllowInsecureHTTP          bool
	AllowHostDesktop           bool
	DesktopPolicyFile          string `json:"DesktopPolicyFile,omitempty"`
	AllowAndroid               bool
	ADBExecutable              string
	AndroidAgentJAR            string
	AndroidGuestDir            string
	EmulatorExecutable         string
	MobilePolicyFile           string `json:"MobilePolicyFile,omitempty"`
	AllowAndroidRoot           bool
	AllowAndroidDeviceOwner    bool
	AllowAndroidInsecureTCP    bool
	AllowAndroidVirtualDisplay bool
	AllowAndroidSandbox        bool
	ContainerRuntime           string
	DockerScope                string
	DockerHost                 string
	AllowedImages              []string
	BrowserExecutable          string
	BrowserOrigins             []string
	DisableBrowser             bool
	WSLCSession                string
	WSLCWorkspaceVHDBytes      int64
	WSLCAllowUnboundedPids     bool
}

// Only systemd and launchd start a separate connect process. Keep its argument
// order stable, including repeated image and origin flags.
func (r RuntimeOptions) appendArgs(args []string) []string {
	args = append(args, "--local-listen", r.LocalListen)
	if r.AllowHostDesktop {
		args = append(args, "--allow-host-desktop")
	}
	if r.DesktopPolicyFile != "" {
		args = append(args, "--desktop-policy-file", r.DesktopPolicyFile)
	}
	args = r.appendAndroidArgs(args)
	if r.AllowInsecureHTTP {
		args = append(args, "--allow-insecure-http")
	}
	if r.DockerScope != "" {
		args = append(args, "--docker-scope", r.DockerScope, "--container-runtime", r.ContainerRuntime)
		if r.DockerHost != "" {
			args = append(args, "--docker-host", r.DockerHost)
		}
		for _, image := range r.AllowedImages {
			args = append(args, "--image", image)
		}
	}
	if r.DisableBrowser {
		args = append(args, "--disable-browser")
	} else if r.BrowserExecutable != "" {
		args = append(args, "--browser-executable", r.BrowserExecutable)
		for _, origin := range r.BrowserOrigins {
			args = append(args, "--browser-origin", origin)
		}
	}
	if r.WSLCSession != "" {
		args = append(args, "--wslc-session", r.WSLCSession)
	}
	if r.WSLCWorkspaceVHDBytes != 0 {
		args = append(args, "--wslc-workspace-vhd-bytes", strconv.FormatInt(r.WSLCWorkspaceVHDBytes, 10))
	}
	if r.WSLCAllowUnboundedPids {
		args = append(args, "--wslc-allow-unbounded-pids")
	}
	return args
}

func (r RuntimeOptions) appendAndroidArgs(args []string) []string {
	if r.AllowAndroid {
		args = append(args, "--allow-android")
	}
	for _, option := range []struct{ flag, value string }{
		{"--adb-executable", r.ADBExecutable},
		{"--android-agent-jar", r.AndroidAgentJAR},
		{"--mobile-policy-file", r.MobilePolicyFile},
	} {
		if option.value != "" {
			args = append(args, option.flag, option.value)
		}
	}
	if r.AllowAndroid {
		for _, option := range []struct{ flag, value string }{
			{"--android-guest-dir", r.AndroidGuestDir},
			{"--emulator-executable", r.EmulatorExecutable},
		} {
			if option.value != "" {
				args = append(args, option.flag, option.value)
			}
		}
	}
	for _, option := range []struct {
		flag    string
		enabled bool
	}{
		{"--allow-android-root", r.AllowAndroidRoot},
		{"--allow-android-device-owner", r.AllowAndroidDeviceOwner},
		{"--allow-android-insecure-tcp", r.AllowAndroidInsecureTCP},
	} {
		if option.enabled {
			args = append(args, option.flag)
		}
	}
	if r.AllowAndroid {
		for _, option := range []struct {
			flag    string
			enabled bool
		}{
			{"--allow-android-virtual-display", r.AllowAndroidVirtualDisplay},
			{"--allow-android-sandbox", r.AllowAndroidSandbox},
		} {
			if option.enabled {
				args = append(args, option.flag)
			}
		}
	}
	return args
}
