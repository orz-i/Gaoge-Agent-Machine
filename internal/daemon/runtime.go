package daemon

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
