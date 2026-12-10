package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type operationRequestBackend struct {
	machine.ContainerBackend
	request machine.OperationRequest
	calls   int
}

func (b *operationRequestBackend) Close() error { return nil }

func (b *operationRequestBackend) Inspect(_ context.Context, id string) (machine.ContainerInfo, error) {
	return machine.ContainerInfo{Info: machine.Info{ID: id, Backend: "docker", State: machine.Running}}, nil
}

func (b *operationRequestBackend) SubmitOperation(_ context.Context, _ string, id string, req machine.OperationRequest) (machine.OperationReceipt, error) {
	b.request = req
	b.calls++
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
	req := v1.OperationRequest{Commands: []v1.Command{{Args: []string{"one", "arg"}, Dir: "sub"}, {Args: []string{"two"}}}, TimeoutMS: 1234, Input: []byte("stdin")}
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
			{Command: cmd, Commands: []v1.Command{cmd}},
			{Commands: []v1.Command{cmd, {}}},
			{Commands: slices.Repeat([]v1.Command{cmd}, 17)},
			{Commands: []v1.Command{cmd}, TimeoutMS: 99},
			{Command: cmd, TimeoutMS: 600001},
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
			if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || w.Code != 400 || detail.Code != "invalid_request" {
				t.Fatalf("request %+v: HTTP %d %s, %v", req, w.Code, w.Body.String(), err)
			}
		}
	}
	if backend.calls != 0 {
		t.Fatal("invalid requests reached the backend")
	}
}
