package androidnode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type Envelope struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

var defaultNode = New()

func encodeEnvelope(env Envelope) string {
	data, err := json.Marshal(env)
	if err != nil {
		return `{"ok":false,"error":"failed to encode response"}`
	}
	return string(data)
}

func runBridge(secrets []string, fn func() (any, error)) (result string) {
	defer func() {
		if recover() != nil {
			result = `{"ok":false,"error":"internal node panic"}`
		}
	}()
	data, err := fn()
	if err != nil {
		return encodeEnvelope(Envelope{OK: false, Error: sanitizeError(err, secrets...)})
	}
	return encodeEnvelope(Envelope{OK: true, Data: data})
}

func HandlePair(dataDir, serverURL, token, name string, allowInsecure bool, identityJSON string) string {
	return runBridge([]string{token}, func() (any, error) {
		var id Identity
		if err := json.Unmarshal([]byte(identityJSON), &id); err != nil {
			return nil, fmt.Errorf("invalid identity JSON: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		creds, err := Pair(ctx, dataDir, serverURL, token, name, allowInsecure, id)
		if err != nil {
			return nil, err
		}
		return struct {
			ServerURL    string `json:"serverUrl"`
			NodePublicID string `json:"nodePublicId"`
		}{
			ServerURL:    creds.ServerURL,
			NodePublicID: creds.NodePublicID,
		}, nil
	})
}

func HandleStart(configJSON string) string {
	return runBridge(nil, func() (any, error) {
		var cfg Config
		if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
			return nil, fmt.Errorf("invalid config JSON: %w", err)
		}
		if err := defaultNode.Start(cfg); err != nil {
			return nil, err
		}
		return nil, nil
	})
}

func HandleStop() string {
	return runBridge(nil, func() (any, error) {
		return nil, defaultNode.Stop()
	})
}

func HandleStatus(dataDir string) string {
	return runBridge(nil, func() (any, error) {
		return defaultNode.Status(dataDir), nil
	})
}

func HandleUpdateReadiness(readinessJSON string) string {
	return runBridge(nil, func() (any, error) {
		var readiness Readiness
		if err := json.Unmarshal([]byte(readinessJSON), &readiness); err != nil {
			return nil, fmt.Errorf("invalid readiness JSON: %w", err)
		}
		defaultNode.UpdateReadiness(readiness)
		return nil, nil
	})
}

func HandleSavePolicy(dataDir, policyJSON string) string {
	return runBridge(nil, func() (any, error) {
		grants, err := SavePolicy(dataDir, policyJSON)
		if err != nil {
			return nil, err
		}
		return struct {
			Grants int `json:"grants"`
		}{Grants: grants}, nil
	})
}

func HandleReadPolicy(dataDir string) string {
	return runBridge(nil, func() (any, error) {
		policy, err := ReadPolicy(dataDir)
		if err != nil {
			return nil, err
		}
		return struct {
			Policy string `json:"policy"`
		}{Policy: policy}, nil
	})
}

func HandlePolicyTemplate(identityJSON string) string {
	return runBridge(nil, func() (any, error) {
		var id Identity
		if err := json.Unmarshal([]byte(identityJSON), &id); err != nil {
			return nil, fmt.Errorf("invalid identity JSON: %w", err)
		}
		policy, err := PolicyTemplate(id)
		if err != nil {
			return nil, err
		}
		return struct {
			Policy string `json:"policy"`
		}{Policy: policy}, nil
	})
}

func HandleClearCredentials(dataDir string) string {
	return runBridge(nil, func() (any, error) {
		if defaultNode.IsRunning() {
			return nil, errors.New("stop node before clearing credentials")
		}
		return nil, ClearCredentials(dataDir)
	})
}

func HandleHasCredentials(dataDir string) string {
	return runBridge(nil, func() (any, error) {
		paired, serverURL, nodePublicID := LoadCredentialsSummary(dataDir)
		return struct {
			Paired       bool   `json:"paired"`
			ServerURL    string `json:"serverUrl"`
			NodePublicID string `json:"nodePublicId"`
		}{
			Paired:       paired,
			ServerURL:    serverURL,
			NodePublicID: nodePublicID,
		}, nil
	})
}
