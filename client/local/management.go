// Package local discovers and controls explicitly selected local GAM runtimes.
package local

import (
	"context"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func open(dir string, saved v1.ConnectStatus) (*client.Client, string, error) {
	if err := platform.CheckPrivateDir(dir); err != nil {
		return nil, "", err
	}
	if client.ValidateManagementStatus(saved) != nil || !saved.ProcessRunning || !saved.LocalAPI.Listening {
		return nil, "", errors.New("invalid local runtime metadata")
	}
	token, err := connectstate.LoadToken(dir)
	if err != nil {
		return nil, "", err
	}
	api, err := client.New("http://"+saved.LocalAPI.Address, token)
	if err != nil {
		return nil, "", err
	}
	return api, token, nil
}

func LiveStatus(ctx context.Context, dir string, saved v1.ConnectStatus) (v1.ConnectStatus, error) {
	api, _, err := open(dir, saved)
	if err != nil {
		return v1.ConnectStatus{}, err
	}
	defer api.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return api.VerifyLocalInstance(ctx, saved)
}

// Discover returns the verified endpoint and its session credential. Do not log
// or persist the token. A failed or stale probe never returns a credential.
func Discover(ctx context.Context, dir string) (endpoint, token string, err error) {
	if err := platform.CheckPrivateDir(dir); err != nil {
		return "", "", err
	}
	saved, err := connectstate.LoadRuntime(dir)
	if err != nil {
		return "", "", err
	}
	api, token, err := open(dir, saved)
	if err != nil {
		return "", "", err
	}
	defer api.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	live, err := api.VerifyLocalInstance(ctx, saved)
	if err != nil {
		return "", "", err
	}
	return "http://" + live.LocalAPI.Address, token, nil
}

// RequestShutdown never acts on a saved PID or a service-manager status.
func RequestShutdown(ctx context.Context, dir string) error {
	if err := platform.CheckPrivateDir(dir); err != nil {
		return err
	}
	saved, err := connectstate.LoadRuntime(dir)
	if err != nil {
		return err
	}
	api, _, err := open(dir, saved)
	if err != nil {
		return err
	}
	defer api.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return api.ShutdownLocalInstance(ctx, saved)
}
