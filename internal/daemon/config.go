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
	var c Config
	data, err := platform.ReadPrivateFile(m.configPath())
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil || c.validate() != nil {
		return Config{}, errors.New("invalid GAM daemon configuration")
	}
	return c, nil
}

// Config returns the last installed service configuration from its private file.
func (m *Manager) Config() (Config, error) { return m.loadConfig() }
