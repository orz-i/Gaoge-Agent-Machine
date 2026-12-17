package android

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
)

func Pair(ctx context.Context, runner ADBRunner, addr, code string) error {
	if err := validatePairAddress(addr); err != nil {
		return err
	}
	code = strings.TrimSpace(code)
	if err := validatePairCode(code); err != nil {
		return err
	}
	var stdout, stderr bytes.Buffer
	exitCode, err := runner.Run(ctx, []string{"pair", addr}, strings.NewReader(code+"\n"), &stdout, &stderr)
	if err == nil && exitCode == 0 {
		return nil
	}
	message := formatADBStderr(&stderr)
	if message != "" {
		return sanitizedPairError(addr, code, message)
	}
	if err != nil {
		safeError := strings.ReplaceAll(err.Error(), code, "[redacted]")
		safeError = strings.Join(strings.FieldsFunc(safeError, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}), " ")
		return sanitizedPairError(addr, code, safeError)
	}
	return sanitizedPairError(addr, code, fmt.Sprintf("exit status %d", exitCode))
}

func sanitizedPairError(addr, code, detail string) error {
	message := fmt.Sprintf("ADB pairing %s failed: %s", addr, detail)
	return errors.New(strings.ReplaceAll(message, code, "[redacted]"))
}

func PairWithExecutable(ctx context.Context, adbExecutable, addr, code string) error {
	executable, err := exec.LookPath(executableOrADB(adbExecutable))
	if err != nil {
		return fmt.Errorf("find adb: %w", err)
	}
	return Pair(ctx, OSADBRunner{Executable: executable}, addr, code)
}

func validatePairAddress(addr string) error {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil || host == "" || strings.HasPrefix(host, "-") {
		return errors.New("invalid Android pairing address")
	}
	for _, r := range host {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("invalid Android pairing address")
		}
	}
	for _, r := range portText {
		if r < '0' || r > '9' {
			return errors.New("invalid Android pairing port")
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("invalid Android pairing port")
	}
	return nil
}

func validatePairCode(code string) error {
	if code == "" || len(code) > 64 {
		return errors.New("invalid Android pairing code")
	}
	for _, r := range code {
		if r > 0x7e || r < 0x21 || unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("invalid Android pairing code")
		}
	}
	return nil
}
