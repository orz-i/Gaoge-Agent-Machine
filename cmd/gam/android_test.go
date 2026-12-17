package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func TestTerminalWorkerRejectsPositionalArgumentsWithWorkspace(t *testing.T) {
	err := run(context.Background(), []string{
		"terminal-worker", "--workspace", t.TempDir(), "extra",
	}, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil {
		t.Fatal("terminal-worker accepted an extra positional argument")
	}
}

func TestAndroidUsageAndFlagErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{args: []string{"android"}, want: androidUsage},
		{args: []string{"android", "--help"}, want: androidUsage},
		{args: []string{"android", "avd"}, want: "usage: gam android avd"},
		{args: []string{"android", "avd", "--help"}, want: "usage: gam android avd"},
	} {
		var stdout bytes.Buffer
		if err := run(context.Background(), tc.args, strings.NewReader(""), &stdout, io.Discard); err != nil {
			t.Fatalf("%q: %v", tc.args, err)
		}
		if !strings.Contains(stdout.String(), tc.want) {
			t.Errorf("%q output = %q, want %q", tc.args, stdout.String(), tc.want)
		}
	}
	for _, args := range [][]string{
		{"android", "devices", "--unknown"},
		{"android", "pair", "--code", "123456"},
		{"android", "avd", "list", "--unknown"},
	} {
		if err := run(context.Background(), args, strings.NewReader(""), io.Discard, io.Discard); err == nil {
			t.Errorf("accepted invalid Android arguments %q", args)
		}
	}
}

func TestAndroidPairRequiresAddressAndStdinCode(t *testing.T) {
	if err := run(context.Background(), []string{"android", "pair"}, strings.NewReader(""), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "--addr is required") {
		t.Fatalf("pair without address: %v", err)
	}
	if err := run(context.Background(), []string{"android", "pair", "--addr", "127.0.0.1:37123"}, strings.NewReader(""), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "stdin") {
		t.Fatalf("pair with empty stdin: %v", err)
	}
}
