package android

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type pairTestRunner struct {
	args     []string
	stdin    string
	stderr   string
	exitCode int
	runErr   error
}

func (r *pairTestRunner) Run(_ context.Context, args []string, stdin io.Reader, _ io.Writer, stderr io.Writer) (int, error) {
	r.args = append([]string(nil), args...)
	data, err := io.ReadAll(stdin)
	if err != nil {
		return -1, err
	}
	r.stdin = string(data)
	if r.stderr != "" {
		if _, err := io.WriteString(stderr, r.stderr); err != nil {
			return -1, err
		}
	}
	return r.exitCode, r.runErr
}

func (*pairTestRunner) Start(context.Context, []string) (Process, error) {
	return nil, errors.New("unexpected Start")
}

func TestPairPipesCodeOnStdinAndRedactsFailure(t *testing.T) {
	const code = "123456"
	runner := &pairTestRunner{
		stderr:   "pairing rejected, code " + code + "\n",
		exitCode: 1,
		runErr:   errors.New("adb echoed code " + code),
	}
	err := Pair(t.Context(), runner, "127.0.0.1:37199", code)
	if err == nil {
		t.Fatal("Pair succeeded after an ADB failure")
	}
	if runner.stdin != code+"\n" {
		t.Fatalf("pairing stdin = %q", runner.stdin)
	}
	if len(runner.args) != 2 || runner.args[0] != "pair" || runner.args[1] != "127.0.0.1:37199" {
		t.Fatalf("pairing argv contains unexpected values: %v", runner.args)
	}
	if strings.Contains(err.Error(), code) {
		t.Fatalf("pairing error exposed code: %v", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1:37199") {
		t.Fatalf("pairing error omitted address: %v", err)
	}
}

func TestPairValidatesAddressAndCodeBeforeDispatch(t *testing.T) {
	for _, addr := range []string{
		"", "host", ":5555", "-host:5555", "bad host:5555",
		"host:0", "host:65536", "host:abc", "host:+1", "host: 5555",
	} {
		t.Run("address "+addr, func(t *testing.T) {
			runner := &pairTestRunner{}
			if err := Pair(t.Context(), runner, addr, "123456"); err == nil {
				t.Fatalf("Pair accepted address %q", addr)
			}
			if runner.args != nil {
				t.Fatalf("invalid address reached ADB: %v", runner.args)
			}
		})
	}
	for _, code := range []string{"", " ", "bad code", "12\n34", "12\t34", "密码", strings.Repeat("x", 65)} {
		t.Run("code "+code, func(t *testing.T) {
			runner := &pairTestRunner{}
			if err := Pair(t.Context(), runner, "127.0.0.1:5555", code); err == nil {
				t.Fatalf("Pair accepted code %q", code)
			}
			if runner.args != nil {
				t.Fatalf("invalid code reached ADB: %v", runner.args)
			}
		})
	}
}
