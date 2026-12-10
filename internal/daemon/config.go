package daemon

import (
	"encoding/json"
	"errors"
	"path/filepath"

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
	if err := json.Unmarshal(data, &c); err != nil || c.validate() != nil {
		return Config{}, errors.New("invalid GAM daemon configuration")
	}
	return c, nil
}

// ConnectArgs returns the non-secret connect arguments used by service definitions.
func (c Config) ConnectArgs() []string { return c.connectArgs() }

// Config returns the last installed service configuration from its private file.
func (m *Manager) Config() (Config, error) { return m.loadConfig() }
