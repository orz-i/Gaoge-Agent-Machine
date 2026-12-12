package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestListenLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "[::]:0", ":0", "localhost:0"} {
		ln, err := listenLoopback(addr)
		if err == nil {
			closeTestResource(t, ln)
			t.Fatalf("accepted disallowed listener %s", addr)
		}
	}
	ln, err := listenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, ln)
}

func TestServeBrowserDiscoveryAndDisable(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAM_BROWSER_EXECUTABLE", executable)
	for _, tc := range []struct {
		name string
		args []string
		want string
		bad  bool
	}{
		{"automatic", []string{"--workspace", "."}, executable, false},
		{"explicit without origins", []string{"--workspace", ".", "--browser-executable", executable}, executable, false},
		{"origin with discovery", []string{"--workspace", ".", "--browser-origin", "https://example.test"}, executable, false},
		{"disabled", []string{"--workspace", ".", "--disable-browser"}, "", false},
		{"no workspace", nil, "", false},
		{"disabled executable", []string{"--disable-browser", "--browser-executable", executable}, "", true},
		{"disabled empty executable", []string{"--disable-browser", "--browser-executable="}, "", true},
		{"disabled origin", []string{"--disable-browser", "--browser-origin", "https://example.test"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := parseServeOptions(tc.args, io.Discard)
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), "--disable-browser") {
					t.Fatalf("flag conflict: %v", err)
				}
				return
			}
			if err != nil || opts.config.BrowserExecutable != tc.want {
				t.Fatalf("executable=%q error=%v", opts.config.BrowserExecutable, err)
			}
		})
	}
	cfg := server.Config{BrowserOrigins: []string{"https://example.test"}}
	if err := configureBrowser(&cfg, false); err == nil || !strings.Contains(err.Error(), "discovery found none") {
		t.Fatalf("missing browser error=%v", err)
	}
}

func TestServeMaxUploadBytesFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		arg  string
		want int64
		bad  bool
	}{
		{name: "default", want: machine.MaxUploadBytes},
		{name: "custom", arg: "--max-upload-bytes=12345", want: 12345},
		{name: "zero selects default", arg: "--max-upload-bytes=0", want: 0},
		{name: "negative", arg: "--max-upload-bytes=-1", bad: true},
		{name: "above ceiling", arg: "--max-upload-bytes=536870913", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{}
			if tc.arg != "" {
				args = append(args, tc.arg)
			}
			opts, err := parseServeOptions(args, io.Discard)
			if tc.bad {
				if err == nil {
					t.Fatal("invalid upload limit accepted")
				}
				return
			}
			if err != nil || opts.config.MaxUploadBytes != tc.want {
				t.Fatalf("parsed limit = %d, %v; want %d", opts.config.MaxUploadBytes, err, tc.want)
			}
		})
	}
}

func TestServeShutdownClosesListener(t *testing.T) {
	writeErr := errors.New("cannot write service address")
	for _, tt := range []struct {
		name   string
		cancel bool
		out    io.Writer
		want   error
	}{
		{"cancel before serving", true, io.Discard, nil},
		{"address output failure", false, failingWriter{writeErr}, writeErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			service, err := server.New(server.Config{
				Token: strings.Repeat("a", 32), Workspace: t.TempDir(),
				StateDir: filepath.Join(t.TempDir(), "state"), WorkerPath: executable,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer closeTestResource(t, service)
			ln, err := listenLoopback("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if tt.cancel {
				cancel()
			}
			if err := serveHTTP(ctx, &http.Server{Handler: service}, service, ln, tt.out); !errors.Is(err, tt.want) {
				t.Fatalf("serve error %v, want %v", err, tt.want)
			}
			if tcp, ok := ln.(*net.TCPListener); ok {
				if err := tcp.SetDeadline(time.Now()); err != nil && !errors.Is(err, net.ErrClosed) {
					t.Fatal(err)
				}
			}
			if conn, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
				if conn != nil {
					closeTestResource(t, conn)
				}
				t.Fatalf("service listener remains open: %v", err)
			}
		})
	}
}
