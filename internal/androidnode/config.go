package androidnode

import (
	"errors"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const WorkerVersion = "android-app-1"

const (
	PolicyFileName      = "mobile-policy.json"
	CredentialsFileName = "tunnel-credentials.json"
)

type Identity struct {
	MachineID        string `json:"machineId"`
	SerialSuffix     string `json:"serialSuffix"`
	Model            string `json:"model"`
	OSVersion        string `json:"osVersion"`
	SDKInt           int    `json:"sdkInt"`
	Arch             string `json:"arch"`
	BuildFingerprint string `json:"buildFingerprint"`
	SecurityPatch    string `json:"securityPatch"`
	BootID           string `json:"bootId"`
	WorkerVersion    string `json:"workerVersion"`
	WorkerSHA256     string `json:"workerSha256"`
	UID              int    `json:"uid"`
}

type Readiness struct {
	AccessibilityReady bool `json:"accessibilityReady"`
	CanScreenshot      bool `json:"canScreenshot"`
	DisplayWidth       int  `json:"displayWidth"`
	DisplayHeight      int  `json:"displayHeight"`
	DisplayDPI         int  `json:"displayDpi"`
	DisplayRotation    int  `json:"displayRotation"`
}

type Config struct {
	DataDir           string    `json:"dataDir"`
	Identity          Identity  `json:"identity"`
	SocketNetwork     string    `json:"socketNetwork"`
	SocketAddress     string    `json:"socketAddress"`
	AuthToken         string    `json:"authToken"`
	AllowInsecureHTTP bool      `json:"allowInsecureHttp"`
	Readiness         Readiness `json:"readiness"`
}

type StatusSnapshot struct {
	Running            bool   `json:"running"`
	Paired             bool   `json:"paired"`
	ServerURL          string `json:"serverUrl"`
	NodePublicID       string `json:"nodePublicId"`
	TunnelState        string `json:"tunnelState"`
	LastError          string `json:"lastError"`
	MachineID          string `json:"machineId"`
	AccessibilityReady bool   `json:"accessibilityReady"`
	CanScreenshot      bool   `json:"canScreenshot"`
	PolicyGrants       int    `json:"policyGrants"`
	PrivilegeTier      string `json:"privilegeTier"`
}

var (
	machineIDPattern    = regexp.MustCompile(`^android-[0-9a-f]{64}$`)
	sha256Pattern       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	tokenPattern        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	bearerPattern       = regexp.MustCompile(`(?i)(bearer\s+)[^\s,}"']+`)
	labeledTokenPattern = regexp.MustCompile(`(?i)(tunnelToken|authToken|pairingToken)(\s*[:=]\s*"?)[^\s,}"']+`)
)

func (id *Identity) Validate() error {
	if !machineIDPattern.MatchString(id.MachineID) {
		return errors.New("identity machineId is invalid")
	}
	if id.WorkerVersion == "" {
		id.WorkerVersion = WorkerVersion
	}
	if !sha256Pattern.MatchString(id.WorkerSHA256) {
		return errors.New("identity workerSha256 is invalid")
	}
	if id.UID < 0 {
		return errors.New("identity uid must be non-negative")
	}
	return nil
}

func (cfg *Config) Validate() error {
	if err := cfg.Identity.Validate(); err != nil {
		return err
	}
	if err := validateDataDir(cfg.DataDir); err != nil {
		return err
	}
	if err := validateSocket(cfg); err != nil {
		return err
	}
	if !tokenPattern.MatchString(cfg.AuthToken) {
		return errors.New("authToken must be 64 lowercase hexadecimal characters")
	}
	return nil
}

func validateDataDir(dataDir string) error {
	if dataDir == "" || !filepath.IsAbs(dataDir) || hasControl(dataDir) {
		return errors.New("dataDir must be a non-empty absolute path without control characters")
	}
	return nil
}

func validateSocket(cfg *Config) error {
	if cfg.SocketNetwork == "" {
		cfg.SocketNetwork = "unix"
	}
	if cfg.SocketNetwork != "unix" && cfg.SocketNetwork != "tcp" {
		return errors.New("socketNetwork must be unix or tcp")
	}
	if cfg.SocketAddress == "" {
		return errors.New("socketAddress is required")
	}
	if cfg.SocketNetwork == "tcp" {
		host, _, err := net.SplitHostPort(cfg.SocketAddress)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() {
			return errors.New("tcp socketAddress must use a literal loopback IP")
		}
	}
	return nil
}

func hasControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func sanitizeError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	message = bearerPattern.ReplaceAllString(message, "${1}[redacted]")
	message = labeledTokenPattern.ReplaceAllString(message, "${1}${2}[redacted]")
	return message
}
