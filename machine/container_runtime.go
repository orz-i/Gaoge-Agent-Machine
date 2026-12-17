package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// GuestNoNewPrivsEnv requests PR_SET_NO_NEW_PRIVS inside a Linux GAM guest
// worker before spawning workload processes (used by container runtimes such
// as WSLC that lack a container-level --security-opt no-new-privileges flag).
const GuestNoNewPrivsEnv = "GAM_GUEST_NO_NEW_PRIVS"

// ContainerBackend captures the stable lifecycle, workspace, file, operation,
// PTY, and desktop surface shared by GAM container backends (Docker and WSLC).
type ContainerBackend interface {
	Close() error
	CreateWorkspace(ctx context.Context) (string, error)
	RemoveWorkspace(ctx context.Context, name string) error
	ListWorkspaces(ctx context.Context) ([]string, error)
	Create(ctx context.Context, cfg ContainerConfig) (ContainerInfo, error)
	Inspect(ctx context.Context, id string) (ContainerInfo, error)
	ListMachines(ctx context.Context) ([]ContainerInfo, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	Run(ctx context.Context, id string, req Command, streams Streams) (ContainerResult, error)
	List(ctx context.Context, id, name string) ([]Entry, error)
	MkdirAll(ctx context.Context, id, name string) error
	RemoveFile(ctx context.Context, id, name string) error
	Upload(ctx context.Context, id, name string, src io.Reader) (int64, error)
	UploadWithLimit(ctx context.Context, id, name string, src io.Reader, limit int64) (int64, error)
	Download(ctx context.Context, id, name string, dst io.Writer) (int64, error)
	SearchFiles(ctx context.Context, id string, req SearchFilesRequest) (SearchFilesResponse, error)
	PatchFile(ctx context.Context, id string, req PatchFileRequest) (PatchFileResponse, error)
	SubmitOperation(ctx context.Context, machineID, id string, req OperationRequest) (OperationReceipt, error)
	QueryOperation(ctx context.Context, machineID, id string) (OperationReceipt, error)
	CancelOperation(ctx context.Context, machineID, id string) (OperationReceipt, error)
	ReadOperationOutput(ctx context.Context, machineID, id, stream string, offset int64, limit int) (OutputChunk, error)
	StartTerminal(ctx context.Context, id string, req Command, size TerminalSize) (*ContainerTerminal, error)
	StartDesktop(ctx context.Context, id string, opts DesktopOptions) (*Desktop, error)
}

var _ ContainerBackend = (*Docker)(nil)

// CheckedUploadBackend is an optional extension so existing ContainerBackend
// implementations retain their interface compatibility.
type CheckedUploadBackend interface {
	UploadWithOptions(ctx context.Context, id, name string, src io.Reader, opts UploadOptions) (int64, string, error)
}

type (
	guestRunFunc            func(ctx context.Context, id string, req Command, streams Streams) (ContainerResult, error)
	guestInspectRunningFunc func(ctx context.Context, id string) (string, error)
)

type guestLayout struct {
	cli        string
	workspace  string
	stateDir   string
	generation string
}

func defaultGuestLayout() guestLayout {
	return guestLayout{cli: guestCLI, workspace: dockerWorkspacePath, stateDir: guestOperationState}
}

// containerTerminalTransport adapts a container runtime's interactive exec I/O
// stream to the shared ContainerTerminal framing supervisor.
type containerTerminalTransport interface {
	WriteFrame(data []byte, deadline time.Duration) error
	ReadFrames(dst *io.PipeWriter)
	Close() error
}

func validateContainerScope(scope string) error {
	if !dockerScopePattern.MatchString(scope) {
		return errors.New("invalid Docker scope: require 1-63 ASCII letters, digits, dots, underscores or hyphens, starting with a letter or digit")
	}
	return nil
}

func containerResourceLabels(scope, kind string) map[string]string {
	labels := map[string]string{dockerOwnerLabel: kind}
	if scope != "" {
		labels[dockerScopeLabel] = scope
	}
	return labels
}

func ownsContainerResource(labels map[string]string, scope, kind string) bool {
	return labels[dockerOwnerLabel] == kind && (scope == "" || labels[dockerScopeLabel] == scope)
}

func (g guestLayout) file(ctx context.Context, run guestRunFunc, id, action, name string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if _, err := localPath(name); err != nil {
		return err
	}
	var stderr bytes.Buffer
	argv := append([]string{g.cli, action, "--workspace", g.workspace}, args...)
	argv = append(argv, "--", name)
	result, err := run(ctx, id, Command{Args: argv},
		Streams{Stdin: stdin, Stdout: stdout, Stderr: &stderr})
	if err != nil {
		return err
	}
	if result.ExitCode == nil {
		return ErrOutcomeUnknown
	}
	if *result.ExitCode != 0 {
		if action == "write" && slices.Contains(args, "--result-json") {
			err := decodeGuestCodingError(stderr.Bytes())
			if errors.Is(err, ErrFileTooLarge) {
				return fmt.Errorf("%w: %w", ErrUploadLimit, err)
			}
			return err
		}
		if action == "search-files" || action == "patch-file" {
			return decodeGuestCodingError(stderr.Bytes())
		}
		if action == "write" && bytes.Contains(stderr.Bytes(), []byte(ErrUploadLimit.Error())) {
			return fmt.Errorf("%w: %s", ErrUploadLimit, stderr.String())
		}
		return fmt.Errorf("guest %s exited %d: %s", action, *result.ExitCode, stderr.String())
	}
	return nil
}

func guestFileWith(ctx context.Context, run guestRunFunc, id, action, name string, stdin io.Reader, stdout io.Writer, args ...string) error {
	return defaultGuestLayout().file(ctx, run, id, action, name, stdin, stdout, args...)
}

func (g guestLayout) list(ctx context.Context, run guestRunFunc, id, name string) ([]Entry, error) {
	var out bytes.Buffer
	if err := g.file(ctx, run, id, "ls", name, nil, &out); err != nil {
		return nil, err
	}
	var entries []Entry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		return nil, fmt.Errorf("decode guest file list: %w", err)
	}
	return entries, nil
}

func guestListWith(ctx context.Context, run guestRunFunc, id, name string) ([]Entry, error) {
	return defaultGuestLayout().list(ctx, run, id, name)
}

func (g guestLayout) uploadWithLimit(ctx context.Context, run guestRunFunc, id, name string, src io.Reader, limit int64) (int64, error) {
	limit, err := uploadLimit(limit)
	if err != nil {
		return 0, err
	}
	count := new(byteCounter)
	stream := &uploadStreamReader{src: countingReader{io.LimitReader(src, limit+1), count}}
	err = g.file(ctx, run, id, "write", name, stream, nil,
		"--max-upload-bytes", strconv.FormatInt(limit, 10), "--chunked")
	if stream.err != nil && !errors.Is(stream.err, io.EOF) {
		err = errors.Join(err, stream.err)
	}
	if count.n > limit {
		err = errors.Join(err, ErrUploadLimit)
	}
	return count.n, err
}

func guestUploadWithLimit(ctx context.Context, run guestRunFunc, id, name string, src io.Reader, limit int64) (int64, error) {
	return defaultGuestLayout().uploadWithLimit(ctx, run, id, name, src, limit)
}

func (g guestLayout) uploadWithOptions(ctx context.Context, run guestRunFunc, id, name string, src io.Reader, opts UploadOptions) (int64, string, error) {
	ifMatch, err := normalizeSHA256Hex(opts.IfMatchSHA256)
	if err != nil {
		return 0, "", err
	}
	limit, err := uploadLimit(opts.MaxBytes)
	if err != nil {
		return 0, "", err
	}
	count := new(byteCounter)
	stream := &uploadStreamReader{src: countingReader{io.LimitReader(src, limit+1), count}}
	var out bytes.Buffer
	err = g.file(ctx, run, id, "write", name, stream, &out,
		"--max-upload-bytes", strconv.FormatInt(limit, 10), "--chunked", "--result-json", "--if-match-sha256", ifMatch)
	if stream.err != nil && !errors.Is(stream.err, io.EOF) {
		err = errors.Join(err, stream.err)
	}
	if count.n > limit {
		err = errors.Join(err, ErrUploadLimit)
	}
	if err != nil {
		return count.n, "", err
	}
	var transfer v1.Transfer
	if err = json.Unmarshal(out.Bytes(), &transfer); err != nil {
		return count.n, "", fmt.Errorf("decode guest upload: %w", err)
	}
	return transfer.Bytes, transfer.SHA256, nil
}

func guestUploadWithOptions(ctx context.Context, run guestRunFunc, id, name string, src io.Reader, opts UploadOptions) (int64, string, error) {
	return defaultGuestLayout().uploadWithOptions(ctx, run, id, name, src, opts)
}

func (g guestLayout) download(ctx context.Context, run guestRunFunc, id, name string, dst io.Writer) (int64, error) {
	count := new(byteCounter)
	err := g.file(ctx, run, id, "read", name, nil, countingWriter{dst, count})
	return count.n, err
}

func guestDownloadWith(ctx context.Context, run guestRunFunc, id, name string, dst io.Writer) (int64, error) {
	return defaultGuestLayout().download(ctx, run, id, name, dst)
}

func (g guestLayout) operation(
	ctx context.Context,
	inspectRunning guestInspectRunningFunc,
	run guestRunFunc,
	machineID, action, id string,
	req *OperationRequest,
	args ...string,
) ([]byte, error) {
	if !operationID.MatchString(id) {
		return nil, errors.New("invalid operation ID")
	}
	fullID, err := inspectRunning(ctx, machineID)
	if err != nil {
		return nil, err
	}
	argv := []string{g.cli, "operation", action, "--state-dir", g.stateDir, "--workspace", g.workspace, "--id", id, "--machine-id", fullID}
	if g.generation != "" {
		argv = append(argv, "--generation", g.generation)
	} else {
		argv = append(argv, "--guest-generation")
	}
	// Bound the guest cancellation wait to a short control call. The cancel
	// marker remains valid if the caller disconnects before the receipt.
	if action == "cancel" {
		timeout := 5 * time.Second
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
			timeout = time.Until(deadline)
		}
		if timeout <= 0 {
			return nil, context.DeadlineExceeded
		}
		argv = append(argv, "--timeout", timeout.String())
	}
	argv = append(argv, args...)
	var out, stderr bytes.Buffer
	streams := Streams{Stdout: &out, Stderr: &stderr}
	if req != nil {
		encoded, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		argv = append(argv, "--request-json")
		streams.Stdin = bytes.NewReader(encoded)
	}
	result, err := run(ctx, fullID, Command{Args: argv}, streams)
	if err != nil {
		return out.Bytes(), err
	}
	if result.ExitCode == nil {
		return out.Bytes(), ErrOutcomeUnknown
	}
	if *result.ExitCode != 0 {
		message := stderr.String()
		if bytes.Contains(stderr.Bytes(), []byte(ErrOperationConflict.Error())) {
			return out.Bytes(), fmt.Errorf("%w: %s", ErrOperationConflict, message)
		}
		return out.Bytes(), fmt.Errorf("guest operation %s exited %d: %s", action, *result.ExitCode, message)
	}
	return out.Bytes(), nil
}

func (g guestLayout) submitOperation(
	ctx context.Context,
	inspectRunning guestInspectRunningFunc,
	run guestRunFunc,
	machineID, id string,
	req OperationRequest,
) (OperationReceipt, error) {
	req, err := normalizeOperation(req)
	if err != nil {
		return OperationReceipt{}, err
	}
	data, err := g.operation(ctx, inspectRunning, run, machineID, "submit", id, &req)
	r, err := decodeReceipt(data, err)
	// The caller supplies a stable ID before dispatch, so it can query after
	// losing the control connection without inventing a new operation.
	if err != nil && r.ID == "" && errors.Is(err, ErrOutcomeUnknown) {
		r = unknownReceipt(id, OperationReceipt{}, err)
	}
	return r, err
}

func guestSubmitOperationWith(
	ctx context.Context,
	inspectRunning guestInspectRunningFunc,
	run guestRunFunc,
	machineID, id string,
	req OperationRequest,
) (OperationReceipt, error) {
	return defaultGuestLayout().submitOperation(ctx, inspectRunning, run, machineID, id, req)
}

func (g guestLayout) queryOperation(
	ctx context.Context,
	inspectRunning guestInspectRunningFunc,
	run guestRunFunc,
	machineID, id string,
) (OperationReceipt, error) {
	data, err := g.operation(ctx, inspectRunning, run, machineID, "query", id, nil)
	return decodeReceipt(data, err)
}

func guestQueryOperationWith(ctx context.Context, inspectRunning guestInspectRunningFunc, run guestRunFunc, machineID, id string) (OperationReceipt, error) {
	return defaultGuestLayout().queryOperation(ctx, inspectRunning, run, machineID, id)
}

func (g guestLayout) cancelOperation(
	ctx context.Context,
	inspectRunning guestInspectRunningFunc,
	run guestRunFunc,
	machineID, id string,
) (OperationReceipt, error) {
	data, err := g.operation(ctx, inspectRunning, run, machineID, "cancel", id, nil)
	return decodeReceipt(data, err)
}

func guestCancelOperationWith(ctx context.Context, inspectRunning guestInspectRunningFunc, run guestRunFunc, machineID, id string) (OperationReceipt, error) {
	return defaultGuestLayout().cancelOperation(ctx, inspectRunning, run, machineID, id)
}

func (g guestLayout) readOperationOutput(
	ctx context.Context,
	inspectRunning guestInspectRunningFunc,
	run guestRunFunc,
	machineID, id, stream string,
	offset int64,
	limit int,
) (OutputChunk, error) {
	data, err := g.operation(
		ctx, inspectRunning, run, machineID, "output", id, nil,
		"--stream", stream, "--offset", strconv.FormatInt(offset, 10), "--limit", strconv.Itoa(limit),
	)
	var chunk OutputChunk
	if err != nil {
		return chunk, err
	}
	err = json.Unmarshal(data, &chunk)
	return chunk, err
}

func guestReadOperationOutputWith(ctx context.Context, inspectRunning guestInspectRunningFunc, run guestRunFunc, machineID, id, stream string, offset int64, limit int) (OutputChunk, error) {
	return defaultGuestLayout().readOperationOutput(ctx, inspectRunning, run, machineID, id, stream, offset, limit)
}
