package app

import "time"

const maxPollSamples = 30

func (s *Snapshot) pollSample(started, completed time.Time) PollSample {
	sample := PollSample{
		At: completed, Duration: completed.Sub(started),
		Service: s.Status.Service, LocalAPI: s.Status.LocalAPI, Tunnel: s.Status.Tunnel,
		StatusError: s.Status.CurrentError, MachineError: s.MachineError,
		MachineCount: len(s.Machines),
	}
	for _, machine := range s.Machines {
		if machine.State == "running" {
			sample.RunningCount++
		}
	}
	return sample
}

func (m *MonitorState) record(sample PollSample) {
	if len(m.Samples) == maxPollSamples {
		copy(m.Samples, m.Samples[1:])
		m.Samples = m.Samples[:maxPollSamples-1]
	}
	m.Samples = append(m.Samples, sample)
	// Count failed reads once, even if both endpoints failed. An authenticated
	// stopped/disconnected state is still a successful status request.
	if sample.StatusError != "" || sample.MachineError != "" {
		m.ConsecutiveFailures++
		return
	}
	m.ConsecutiveFailures = 0
	m.LastSuccessAt = sample.At
}
