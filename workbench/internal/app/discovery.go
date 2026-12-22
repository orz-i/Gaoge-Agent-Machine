package app

import (
	"context"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/client/local"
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
	instance, err := local.Discover(ctx, stateDir)
	if err != nil {
		return Profile{}, err
	}
	return NewProfile(name, instance.Endpoint(), instance.Token())
}
