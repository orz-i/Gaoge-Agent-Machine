package daemon

import "strconv"

// RuntimeOptions is the durable, non-secret subset of the service settings.
// Pairing credentials, management tokens and callbacks live only in the CLI.
type RuntimeOptions struct {
	LocalListen             string
	AllowInsecureHTTP       bool
	AllowHostDesktop        bool
	DesktopPolicyFile       string `json:"DesktopPolicyFile,omitempty"`
	AllowAndroid            bool
	ADBExecutable           string
	AndroidAgentJAR         string
	MobilePolicyFile        string `json:"MobilePolicyFile,omitempty"`
	AllowAndroidRoot        bool
	AllowAndroidDeviceOwner bool
	AllowAndroidInsecureTCP bool
	ContainerRuntime        string
	DockerScope             string
	DockerHost              string
	AllowedImages           []string
	BrowserExecutable       string
	BrowserOrigins          []string
	DisableBrowser          bool
	WSLCSession             string
	WSLCWorkspaceVHDBytes   int64
	WSLCAllowUnboundedPids  bool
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
	if r.ADBExecutable != "" {
		args = append(args, "--adb-executable", r.ADBExecutable)
	}
	if r.AndroidAgentJAR != "" {
		args = append(args, "--android-agent-jar", r.AndroidAgentJAR)
	}
	if r.MobilePolicyFile != "" {
		args = append(args, "--mobile-policy-file", r.MobilePolicyFile)
	}
	if r.AllowAndroidRoot {
		args = append(args, "--allow-android-root")
	}
	if r.AllowAndroidDeviceOwner {
		args = append(args, "--allow-android-device-owner")
	}
	if r.AllowAndroidInsecureTCP {
		args = append(args, "--allow-android-insecure-tcp")
	}
	return args
}
