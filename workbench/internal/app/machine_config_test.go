package app

import (
	"math"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestMachineResourcesPreviewAndSubmit(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want v1.CreateMachine
	}{
		{"", v1.CreateMachine{}},
		{"{}" + strings.Repeat(" ", MaxArgvBytes-2), v1.CreateMachine{}},
		{`{"memory":0,"tmpfs_size":469762048}`, v1.CreateMachine{TmpfsSize: 448 << 20}},
		{`{"memory":6291456,"shm_size":4718592}`, v1.CreateMachine{Memory: 6 << 20, ShmSize: 4718592}},
		{
			`{"nano_cpus":92233720368547,"pids_limit":9223372036854775807,"memory":9223372036854775807,"network_mode":"bridge","tmpfs_size":4096,"shm_size":9223372036854771711}`,
			v1.CreateMachine{NanoCPUs: 92_233_720_368_547, PidsLimit: math.MaxInt64, Memory: math.MaxInt64, NetworkMode: "bridge", TmpfsSize: 4096, ShmSize: math.MaxInt64 - 4096},
		},
	} {
		draft, err := ParseMachineResources(tc.raw)
		if err != nil || draft != tc.want {
			t.Fatalf("resource preview %.160q = %+v / %v", tc.raw, draft, err)
		}
		if _, err := ParseMachineConfig("", "", tc.raw); err == nil {
			t.Fatal("submission accepted a draft without identities")
		}
		cfg, err := ParseMachineConfig("allowed:image", "gam-workspace-existing", tc.raw)
		draft.Image, draft.Workspace = "allowed:image", "gam-workspace-existing"
		if err != nil || cfg != draft {
			t.Fatalf("submitted %+v / %v, want %+v", cfg, err, draft)
		}
	}
}

func TestMachineResourcesRejectAmbiguousAndInvalidRequests(t *testing.T) {
	for _, raw := range []string{
		`null`, `[]`, `{`, `{"memory":0,}`, `{} null`, `{} ]`, `{"memory":0`, "{}" + strings.Repeat(" ", MaxArgvBytes-1),
		`{"image":"override"}`, `{"workspace":"override"}`, `{"Memory":0}`, `{"ſhm_size":4096}`,
		`{"memory":0,"memory":1}`, `{"pids_limit":2,"\u0070ids_limit":0}`, `{"network_mode": null }`, `{"memory":null}`,
		`{"memory":"6291456"}`, `{"network_mode":1}`, `{"network_mode":"host"}`, `{"pids_limit":1.0}`, `{"pids_limit":9223372036854775808}`,
		`{"nano_cpus":9999999}`, `{"nano_cpus":92233720368548}`, `{"memory":6291455}`, `{"tmpfs_size":4095}`, `{"shm_size":-1}`,
		`{"memory":6291456,"shm_size":4718593}`, `{"tmpfs_size":469762049}`, `{"memory":9223372036854775807,"shm_size":9223372036854775807,"tmpfs_size":4096}`,
	} {
		_, previewErr := ParseMachineResources(raw)
		_, submitErr := ParseMachineConfig("allowed:image", "gam-workspace-existing", raw)
		if previewErr == nil || submitErr == nil || previewErr.Error() != submitErr.Error() {
			t.Errorf("resource %.160q: preview %v, submit %v", raw, previewErr, submitErr)
		}
	}
}
