package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestClientLocalRootsMethods(t *testing.T) {
	now := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
	wantRoots := []v1.LocalRoot{
		{ID: "local", Name: "workspace", Path: "/tmp/ws", Default: true, CreatedAt: now},
		{ID: "local-root-0123456789abcdef", Name: "Repo", Path: "/tmp/repo", Default: false, CreatedAt: now},
	}

	c := &Client{
		base:  "http://127.0.0.1",
		token: "secret",
		http: &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			if got := r.Header.Get("Authorization"); got != "Bearer secret" {
				t.Fatalf("authorization = %q", got)
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/local/roots":
				data, err := json.Marshal(v1.ListLocalRootsResponse{Roots: wantRoots})
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			case r.Method == http.MethodPost && r.URL.Path == "/v1/local/roots":
				var req v1.AddLocalRootRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatal(err)
				}
				if req.Path != "/tmp/repo" || req.Name != "Repo" {
					t.Fatalf("unexpected AddLocalRootRequest: %+v", req)
				}
				data, err := json.Marshal(wantRoots[1])
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/local/roots/local-root-0123456789abcdef":
				return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader(""))}, nil
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/local/roots/local":
				return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"code":"invalid_request","message":"default local workspace cannot be removed"}`))}, nil
			default:
				t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				return nil, nil
			}
		})},
	}

	ctx := context.Background()
	gotRoots, err := c.ListLocalRoots(ctx)
	if err != nil || !reflect.DeepEqual(gotRoots, wantRoots) {
		t.Fatalf("ListLocalRoots = %+v, %v; want %+v", gotRoots, err, wantRoots)
	}

	gotAdded, err := c.AddLocalRoot(ctx, "/tmp/repo", "Repo")
	if err != nil || gotAdded != wantRoots[1] {
		t.Fatalf("AddLocalRoot = %+v, %v; want %+v", gotAdded, err, wantRoots[1])
	}

	if err := c.RemoveLocalRoot(ctx, wantRoots[1].ID); err != nil {
		t.Fatalf("RemoveLocalRoot: %v", err)
	}

	err = c.RemoveLocalRoot(ctx, "local")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Detail.Code != "invalid_request" {
		t.Fatalf("RemoveLocalRoot(local) err = %v, want 400 invalid_request", err)
	}
}
