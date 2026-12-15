package workbench

import (
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func TestMachineConfigRoundTripLimits(t *testing.T) {
	for _, raw := range []string{
		"", "{}", `{"memory":0,"nano_cpus":0,"pids_limit":0,"network_mode":"","tmpfs_size":0,"shm_size":0}`,
		`{"memory":6291456,"nano_cpus":10000000,"pids_limit":1,"network_mode":"none","tmpfs_size":4096,"shm_size":4096}`,
		`{"memory":9223372036854775807,"nano_cpus":92233720368547,"pids_limit":9223372036854775807,"network_mode":"bridge","tmpfs_size":9223372036854771711,"shm_size":4096}`,
		`{"memory":6291456,"shm_size":4718592}`,
	} {
		v, err := parseResourceValues(raw)
		if err != nil {
			t.Fatalf("decode %q: %v", raw, err)
		}
		encoded, err := v.json()
		if err != nil {
			t.Fatalf("encode %+v: %v", v, err)
		}
		want, err := app.ParseMachineConfig("img", "ws", raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := app.ParseMachineConfig("img", "ws", encoded)
		if err != nil || got != want {
			t.Fatalf("round trip %s -> %+v -> %s: %+v / %v", raw, v, encoded, got, err)
		}
		if v == (resourceValues{}) && encoded != "{}" {
			t.Fatalf("server defaults should be omitted: %s", encoded)
		}
	}
}

func TestMachineConfigRejectsInexactOrOverflowingFormInput(t *testing.T) {
	for _, input := range []resourceValues{
		{cpu: "-0.5"},
		{cpu: "NaN"},
		{cpu: "0.5000000001"},
		{cpu: "1e5"},
		{cpu: "1/2"},
		{cpu: "00.0.1"},
		{memory: "0.1"},
		{memory: "8796093022208"},
		{memory: "-1"},
		{memory: "6 MiB"},
		{pids: "1.0"},
		{pids: "-1"},
		{pids: "9223372036854775808"},
		{pids: "0xff"},
		{tmpfs: "8796093022208"},
		{shm: "-2"},
		{shm: strings.Repeat("9", 4096)},
	} {
		if _, err := input.json(); err == nil {
			t.Errorf("accepted invalid input: %+v", input)
		}
	}
}

func TestMachineConfigRejectsInvalidOrAmbiguousResources(t *testing.T) {
	for _, raw := range []string{
		`{"nano_cpus":9999999}`, `{"nano_cpus":92233720368548}`, `{"memory":6291455}`, `{"pids_limit":-1}`,
		`{"tmpfs_size":4095}`, `{"shm_size":4095}`, `{"memory":6291456,"shm_size":4718593}`,
		`{"tmpfs_size":469762049}`, `{"memory":9223372036854775807,"shm_size":9223372036854775807,"tmpfs_size":4096}`,
		`{"network_mode":"host"}`, `{"image":"override"}`, `{"workspace":"other"}`, `{"memory":null}`,
		`{"memory":10485760,"memory":0}`, `{"pids_limit":1,"PIDS_LIMIT":0}`, `{"pids_limit":1,"\u0070ids_limit":0}`, `{"shm_size":4096,"ſhm_size":0}`,
		`{"tmpfs_size":1.5}`, `{} {}`, `null`, "{}" + strings.Repeat(" ", app.MaxArgvBytes),
	} {
		if _, err := parseResourceValues(raw); err == nil {
			t.Errorf("accepted invalid JSON: %.100q", raw)
		}
	}
}
