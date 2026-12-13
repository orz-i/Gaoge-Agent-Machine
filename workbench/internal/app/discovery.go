package app

import (
	"context"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const defaultLocalProfileName = "本地 GAM"

// DiscoverLocalProfile verifies the private connect state and the live
// authenticated management endpoint before creating a session-only profile.
// It never reads tunnel-credentials.json and never stores the local token in
// ProfileInfo or any published snapshot.
func DiscoverLocalProfile(stateDir, name string) (Profile, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return discoverLocalProfile(ctx, stateDir, name)
}

func discoverLocalProfile(ctx context.Context, stateDir, name string) (Profile, error) {
	if err := platform.CheckPrivateDir(stateDir); err != nil {
		return Profile{}, err
	}
	saved, err := connectstate.LoadRuntime(stateDir)
	if err != nil {
		return Profile{}, err
	}
	if err := validateManagementStatus(saved); err != nil || !saved.ProcessRunning || !saved.LocalAPI.Listening {
		return Profile{}, errors.New("local GAM runtime is not active")
	}
	token, err := connectstate.LoadToken(stateDir)
	if err != nil {
		return Profile{}, err
	}
	profile, err := NewProfile(name, "http://"+saved.LocalAPI.Address, token)
	if err != nil {
		return Profile{}, err
	}
	api, err := client.New(profile.info.Endpoint, profile.token)
	if err != nil {
		return Profile{}, errors.New("无法验证本机 GAM 状态")
	}
	defer api.Close()
	// Use the same credential retained by the profile, without redirects or a
	// proxy. Saved metadata alone never establishes process liveness.
	live, err := api.ManagementStatus(ctx)
	if err != nil {
		return Profile{}, errors.New("无法验证本机 GAM 状态")
	}
	if err := validateDiscoveredRuntime(live, saved); err != nil {
		return Profile{}, err
	}
	return profile, nil
}

func validateDiscoveredRuntime(live, saved v1.ConnectStatus) error {
	if err := validateManagementStatus(live); err != nil || !live.ProcessRunning || !live.LocalAPI.Listening || live.LocalAPI.Address != saved.LocalAPI.Address {
		return errors.New("local GAM runtime is not active")
	}
	if live.InstanceID != saved.InstanceID || live.PID != saved.PID || !live.StartedAt.Equal(saved.StartedAt) {
		return errors.New("local GAM runtime is not active")
	}
	return nil
}
