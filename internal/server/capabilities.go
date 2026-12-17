package server

import (
	"context"
	"sort"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Capabilities reports configured backends and their actual machine records.
// It matches GET /v1/machines so pairing only reports available capabilities.
func (s *Server) Capabilities(ctx context.Context) ([]string, []v1.Machine, error) {
	backends := []string{}
	items := []v1.Machine{}
	if s.local != nil {
		backends = append(backends, "local")
		items = append(items, s.localRootMachines()...)
	}
	remote := []v1.Machine{}
	if s.docker != nil {
		backends = append(backends, s.containerRuntime)
		list, err := s.docker.ListMachines(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, machine := range list {
			remote = append(remote, s.containerInfo(machine))
		}
	}
	if s.android != nil {
		backends = append(backends, "android")
		if policy, err := s.mobilePolicy.Read(s.mobileFlags); err == nil {
			list, err := s.android.ListDevices(ctx)
			if err != nil {
				return nil, nil, err
			}
			for _, dev := range list {
				if s.androidDiscoverable(policy, dev) {
					remote = append(remote, androidMachineInfo(dev, s.androidSandboxFor(policy, dev).Terminal))
				}
			}
		}
	}
	sort.Slice(remote, func(i, j int) bool { return remote[i].ID < remote[j].ID })
	items = append(items, remote...)
	return backends, items, nil
}
