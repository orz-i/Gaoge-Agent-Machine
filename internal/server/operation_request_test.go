package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type operationRequestBackend struct {
	machine.ContainerBackend
	request machine.OperationRequest
	calls   int
	receipt machine.OperationReceipt
}

func (b *operationRequestBackend) Close() error { return nil }

func (b *operationRequestBackend) Inspect(_ context.Context, id string) (machine.ContainerInfo, error) {
	return machine.ContainerInfo{Info: machine.Info{ID: id, Backend: "docker", State: machine.Running}}, nil
}

func (b *operationRequestBackend) SubmitOperation(_ context.Context, _ string, id string, req machine.OperationRequest) (machine.OperationReceipt, error) {
	b.request = req
	b.calls++
	if b.receipt.ID != "" {
		return b.receipt, nil
	}
	return machine.OperationReceipt{ID: id, State: machine.OperationAccepted}, nil
}

func TestOperationBatchHTTPClient(t *testing.T) {
	t.Parallel()
	s := newLocalTestServer(t)
	backend := new(operationRequestBackend)
	s.docker = backend
	httpServer := httptest.NewServer(s)
	defer httpServer.Close()
	c, err := client.New(httpServer.URL, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req := v1.OperationRequest{Commands: []v1.Command{{Args: []string{"one", "arg"}, Dir: "sub"}, {Args: []string{"two"}, Dir: "."}}, TimeoutMS: 1234, Input: []byte("stdin")}
	receipt, err := c.SubmitOperation(context.Background(), strings.Repeat("a", 64), "batch", req)
	if err != nil || receipt.ID != "batch" || backend.calls != 1 || !reflect.DeepEqual(backend.request, req) {
		t.Fatalf("submission: %+v, %v; transmitted %+v", receipt, err, backend.request)
	}
}

func TestOperationRequestHTTPValidation(t *testing.T) {
	t.Parallel()
	s := newLocalTestServer(t)
	backend := new(operationRequestBackend)
	s.docker = backend
	cmd := v1.Command{Args: []string{"program"}}
	for _, target := range []string{"local", strings.Repeat("a", 64)} {
		for _, req := range []v1.OperationRequest{
			{},
			{Commands: []v1.Command{}},
			{Commands: []v1.Command{cmd, {}}},
			{Commands: slices.Repeat([]v1.Command{cmd}, 17)},
			{Commands: []v1.Command{cmd}, TimeoutMS: 99},
			{Commands: []v1.Command{cmd}, TimeoutMS: 600001},
		} {
			body, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("PUT", "/v1/machines/"+target+"/operations/invalid", strings.NewReader(string(body)))
			r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			var detail v1.Error
			err = json.Unmarshal(w.Body.Bytes(), &detail)
			structurallyInvalid := len(req.Commands) == 2 && len(req.Commands[1].Args) == 0 && detail.Code == "invalid_json"
			if err != nil || w.Code != 400 || (detail.Code != "invalid_request" && !structurallyInvalid) {
				t.Fatalf("request %+v: HTTP %d %s, %v", req, w.Code, w.Body.String(), err)
			}
		}
	}
	if backend.calls != 0 {
		t.Fatal("invalid requests reached the backend")
	}
}

func TestOperationContinueOnErrorHTTPRoundTrip(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	zero, seven := 0, 7
	want := v1.OperationReceipt{
		ID: "continue-batch", MachineID: strings.Repeat("a", 64), State: v1.OperationFailed, AcceptedAt: now, StartedAt: now, FinishedAt: now, ExitCode: &seven,
		Results: []v1.CommandResult{
			{Index: 0, State: v1.OperationFailed, StartedAt: now, FinishedAt: now, ExitCode: &seven, Stdout: "failed stdout", Stderr: "failed stderr", StdoutTruncated: true, StderrTruncated: true, Signal: "signal", Error: "diagnostic"},
			{Index: 1, State: v1.OperationSucceeded, StartedAt: now, FinishedAt: now, ExitCode: &zero, Stdout: "success stdout", Stderr: "success stderr"},
		},
	}
	s := newLocalTestServer(t)
	backend := &operationRequestBackend{receipt: want}
	s.docker = backend
	httpServer := httptest.NewServer(s)
	defer httpServer.Close()
	c, err := client.New(httpServer.URL, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req := v1.OperationRequest{Commands: []v1.Command{{Args: []string{"first"}, Dir: "."}, {Args: []string{"second"}, Dir: "."}}, ContinueOnError: true, TimeoutMS: 1234, Input: []byte("input")}
	receipt, err := c.SubmitOperation(context.Background(), want.MachineID, want.ID, req)
	if err != nil || !reflect.DeepEqual(receipt, want) || !reflect.DeepEqual(backend.request, req) || backend.calls != 1 {
		t.Fatalf("HTTP round-trip: %+v, %v; request %+v", receipt, err, backend.request)
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("PUT", "/v1/machines/"+want.MachineID+"/operations/"+want.ID, strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var wireReceipt map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &wireReceipt); err != nil || w.Code != 200 {
		t.Fatalf("raw HTTP receipt: HTTP %d %s, %v", w.Code, w.Body.String(), err)
	}
	var results []v1.CommandResult
	if err := json.Unmarshal(wireReceipt["results"], &results); err != nil || !reflect.DeepEqual(results, want.Results) {
		t.Fatalf("raw HTTP results: %s, %v", wireReceipt["results"], err)
	}
}
