package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func (m *Manager) configPath() string {
	return filepath.Join(m.options.UserConfigDir, "gam", "daemon.json")
}

func (m *Manager) saveConfig(c Config) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return platform.WritePrivateFile(m.configPath(), append(data, '\n'))
}

func (m *Manager) loadConfig() (Config, error) {
	return LoadConfig(m.configPath())
}

// LoadConfig reads an owner-only saved service configuration. The Windows task
// action uses this exact path to run connect in its own process, without a child.
func LoadConfig(path string) (Config, error) {
	var c Config
	data, err := platform.ReadPrivateFile(path)
	if err != nil {
		return c, err
	}
	if !utf8.Valid(data) || !json.Valid(data) || !validConfigKeys(data, false) {
		return Config{}, errors.New("invalid GAM daemon configuration fields")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("invalid GAM daemon configuration: %w", err)
	}
	if err := c.validate(); err != nil {
		return Config{}, fmt.Errorf("invalid GAM daemon configuration: %w", err)
	}
	return c, nil
}

// The saved formats have only two object levels. encoding/json alone would
// merge duplicate runtime objects or silently clear the policy on a null or
// empty path. Old typed configurations legitimately contain null list fields.
func validConfigKeys(data []byte, runtimeOptions bool) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		key := strings.ToUpper(name)
		var value json.RawMessage
		if err != nil || !ok || seen[key] || dec.Decode(&value) != nil || !validConfigField(name, value, runtimeOptions) {
			return false
		}
		seen[key] = true
	}
	return true
}

func validConfigField(name string, value json.RawMessage, runtimeOptions bool) bool {
	if strings.EqualFold(name, "runtime") {
		return !runtimeOptions && name == "runtime" && validConfigKeys(value, true)
	}
	for _, field := range []string{"DesktopPolicyFile", "MobilePolicyFile"} {
		if strings.EqualFold(name, field) {
			return runtimeOptions && name == field && string(value) != "null" && string(value) != `""`
		}
	}
	return true
}

// ConnectArgs returns the non-secret connect arguments used by service definitions.
func (c Config) ConnectArgs() []string { return c.connectArgs() }

// Config returns the last installed service configuration from its private file.
func (m *Manager) Config() (Config, error) { return m.loadConfig() }
