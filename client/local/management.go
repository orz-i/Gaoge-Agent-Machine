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
	if err := client.ValidateManagementStatus(saved); err != nil {
		return nil, "", err
	}
	if !saved.ProcessRunning || !saved.LocalAPI.Listening {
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

// Instance captures the authenticated identity the caller attached to. Retain it
// if, and only if, your application owns the instance it intends to stop.
type Instance struct {
	Status v1.ConnectStatus
	token  string
}

func (i Instance) Endpoint() string { return "http://" + i.Status.LocalAPI.Address }

// Token returns a session-only credential; do not log or persist it.
func (i Instance) Token() string    { return i.token }
func (i Instance) String() string   { return i.Status.InstanceID }
func (i Instance) GoString() string { return i.String() }

// Shutdown re-verifies the originally attached instance, never a replacement
// that may now be recorded in the same state directory.
func (i Instance) Shutdown(ctx context.Context) error {
	api, err := client.New(i.Endpoint(), i.token)
	if err != nil {
		return err
	}
	defer api.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return api.ShutdownLocalInstance(ctx, i.Status)
}

// Discover returns the verified instance and its session-only credential.
// A failed or stale probe never returns a credential.
func Discover(ctx context.Context, dir string) (Instance, error) {
	if err := platform.CheckPrivateDir(dir); err != nil {
		return Instance{}, err
	}
	saved, err := connectstate.LoadRuntime(dir)
	if err != nil {
		return Instance{}, err
	}
	api, token, err := open(dir, saved)
	if err != nil {
		return Instance{}, err
	}
	defer api.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	live, err := api.VerifyLocalInstance(ctx, saved)
	if err != nil {
		return Instance{}, err
	}
	return Instance{Status: live, token: token}, nil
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
