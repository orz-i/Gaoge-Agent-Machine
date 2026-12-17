package android

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"unicode"
)

type ADBRunner interface {
	Run(context.Context, []string, io.Reader, io.Writer, io.Writer) (int, error)
	Start(context.Context, []string) (Process, error)
}

type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	Kill() error
	Wait() error
}

type OSADBRunner struct{ Executable string }

type execProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser
}

func (r OSADBRunner) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := newCommand(ctx, r.Executable, args)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := cmd.Run()
	return exitCode(cmd, err), err
}

func (r OSADBRunner) Start(ctx context.Context, args []string) (Process, error) {
	cmd := newCommand(ctx, r.Executable, args)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		closeResource(stdin)
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		closeResource(stdin)
		closeResource(stdout)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		closeResource(stdin)
		closeResource(stdout)
		closeResource(stderr)
		return nil, err
	}
	return &execProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr}, nil
}

func (p *execProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *execProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *execProcess) Stderr() io.ReadCloser { return p.stderr }
func (p *execProcess) Kill() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return os.ErrProcessDone
	}
	return p.cmd.Process.Kill()
}
func (p *execProcess) Wait() error { return p.cmd.Wait() }

func exitCode(cmd *exec.Cmd, err error) int {
	if cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode()
	}
	if exitErr := new(exec.ExitError); errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

type DeviceRecord struct {
	Serial      string
	State       string
	Transport   string
	Model       string
	TransportID string
}

func validateSerial(serial string) error {
	if serial == "" || len(serial) > 256 || strings.HasPrefix(serial, "-") {
		return errors.New("invalid adb serial")
	}
	for _, r := range serial {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("invalid adb serial")
		}
	}
	return nil
}

func parseDeviceLine(line string) (DeviceRecord, error) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return DeviceRecord{}, errors.New("invalid adb devices line")
	}
	if err := validateSerial(fields[0]); err != nil {
		return DeviceRecord{}, err
	}
	record := DeviceRecord{Serial: fields[0], State: fields[1], Transport: classifyTransport(fields[0])}
	for _, field := range fields[2:] {
		key, value, ok := strings.Cut(field, ":")
		if !ok {
			continue
		}
		switch key {
		case "model":
			record.Model = value
		case "transport_id":
			record.TransportID = value
		}
	}
	return record, nil
}

func classifyTransport(serial string) string {
	if strings.HasPrefix(serial, "emulator-") {
		return "emulator"
	}
	if strings.Contains(serial, "._adb-tls-connect._tcp") {
		return "tls_mdns"
	}
	if host, _, err := net.SplitHostPort(serial); err == nil && net.ParseIP(host) != nil {
		return "tcp"
	}
	return "usb"
}

func parseDevicesOutput(output string) ([]DeviceRecord, error) {
	var records []DeviceRecord
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices attached") || strings.HasPrefix(line, "* daemon") {
			continue
		}
		record, err := parseDeviceLine(line)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

func closeResource(resource io.Closer) {
	if resource == nil {
		return
	}
	if err := resource.Close(); err != nil {
		return
	}
}
