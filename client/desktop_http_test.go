package client

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func writeDesktopResponse(t *testing.T, w http.ResponseWriter, status int, data []byte) {
	t.Helper()
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if _, err := w.Write(data); err != nil {
		t.Error(err)
	}
}

func strictHandler(t *testing.T, operation http.HandlerFunc) http.Handler {
	t.Helper()
	req := strictRequest("isolated")
	discovery := []byte(wireJSON(t, strictOffer(req)))
	created := []byte(wireJSON(t, strictSession(req)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bearer" || r.ProtoMajor != 1 || !r.Close {
			t.Error("expected one authenticated HTTP/1 request per connection")
		}
		switch r.Method + " " + r.RequestURI {
		case strictList:
			writeDesktopResponse(t, w, 200, discovery)
		case strictOpen:
			body, err := io.ReadAll(r.Body)
			if err != nil || v1.VerifyDesktopContentDigest(body, r.Header.Values("Content-Digest")) != nil {
				t.Errorf("bad strict creation body or digest: %v", err)
			}
			writeDesktopResponse(t, w, 201, created)
		default:
			operation(w, r)
		}
	})
}

func openLoopbackDesktop(t *testing.T, operation http.HandlerFunc) *StrictDesktop {
	t.Helper()
	server := httptest.NewServer(strictHandler(t, operation))
	t.Cleanup(server.Close)
	c, err := New(server.URL, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	h, _, err := c.OpenStrictDesktop(t.Context(), "m", strictRequest("isolated"))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func writeDesktopFrame(t *testing.T, w http.ResponseWriter, id string, data []byte) {
	t.Helper()
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set(v1.DesktopObservationIDHeader, id)
	w.Header().Set(v1.DesktopDisplayIDHeader, "d")
	writeDesktopResponse(t, w, 200, data)
}

func TestStrictDesktopTransportMutationOnce(t *testing.T) {
	t.Parallel()
	frame := strictPNG(t, 320)
	for _, fault := range []string{"disconnect", "truncated error", "timeout", "redirect"} {
		t.Run(fault, func(t *testing.T) {
			var dispatches atomic.Int32
			h := openLoopbackDesktop(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.RequestURI {
				case strictShot:
					writeDesktopFrame(t, w, "o1", frame)
				case strictAction:
					body, err := io.ReadAll(r.Body)
					var parsed v1.DesktopStrictAction
					if err != nil || v1.DecodeDesktopJSON(body, &parsed) != nil {
						t.Errorf("action request: %v", err)
					}
					dispatches.Add(1)
					switch fault {
					case "disconnect":
						panic(http.ErrAbortHandler)
					case "truncated error":
						w.Header().Set("Content-Length", "512")
						writeDesktopResponse(t, w, 409, []byte(`{"code":"stale","message":"lost","delivery":"not_delivered","retry":false}`))
					case "timeout":
						<-r.Context().Done()
					case "redirect":
						http.Redirect(w, r, strictRoot+"/s/replayed", http.StatusSeeOther)
					}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.RequestURI)
				}
			})
			if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := h.Action(ctx, strictClick())
			requireUnknown(t, err)
			if dispatches.Load() != 1 || fault == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("dispatches=%d, err=%v", dispatches.Load(), err)
			}
		})
	}
}

func TestStrictDesktopTakeoverDuringIO(t *testing.T) {
	t.Parallel()
	frame := strictPNG(t, 320)
	_, key := desktopOperator(t)
	transferred := []byte(wireJSON(t, strictTransfer("manual", "t2", 2)))
	for _, op := range []string{strictShot, strictAction} {
		t.Run(op, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			inFlight, release := make(chan struct{}), make(chan struct{})
			var dispatches atomic.Int32
			h := openLoopbackDesktop(t, func(w http.ResponseWriter, r *http.Request) {
				route := r.Method + " " + r.RequestURI
				switch {
				case route == strictControl:
					writeDesktopResponse(t, w, 200, transferred)
				case route == strictShot && r.Header.Get(v1.DesktopControlTokenHeader) == "t2":
					writeDesktopFrame(t, w, "o2", frame)
				case route == op:
					if dispatches.Add(1) != 1 {
						t.Error("duplicate operation")
						return
					}
					close(inFlight)
					select {
					case <-release:
					case <-ctx.Done():
						return
					}
					if op == strictAction {
						panic(http.ErrAbortHandler)
					}
					writeDesktopFrame(t, w, "o1", frame)
				case route == strictShot:
					writeDesktopFrame(t, w, "o1", frame)
				default:
					t.Errorf("unexpected request %s", route)
				}
			})
			if op == strictAction {
				if _, err := h.Screenshot(ctx, "t1"); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() {
				if op == strictAction {
					_, err := h.Action(ctx, strictClick())
					done <- err
					return
				}
				shot, err := h.Screenshot(ctx, "t1")
				if shot.PNG != nil {
					t.Error("published stale frame after transfer")
				}
				done <- err
			}()
			select {
			case <-inFlight:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if _, err := h.Action(ctx, strictClick()); err == nil {
				t.Fatal("concurrent dispatch succeeded")
			}
			manual, err := transferWithKey(ctx, h, key, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1})
			if err != nil {
				t.Fatal(err)
			}
			if shot, err := h.Screenshot(ctx, manual.Token); err != nil || shot.ObservationID != "o2" {
				t.Fatalf("manual frame %q, %v", shot.ObservationID, err)
			}
			close(release)
			if err := <-done; err == nil {
				t.Fatal("old request succeeded")
			} else if op == strictAction {
				requireUnknown(t, err)
			}
		})
	}
}

func TestStrictDesktopMutualTLS(t *testing.T) {
	t.Parallel()
	pub, key := desktopOperator(t)
	clientCert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, clientCert, clientCert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("invalid fixture client certificate")
	}
	var requests atomic.Int32
	handler := strictHandler(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.RequestURI != strictClose {
			t.Errorf("unexpected request %s %s", r.Method, r.RequestURI)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 {
			t.Error("expected mutually authenticated TLS 1.3")
		}
		requests.Add(1)
		handler.ServeHTTP(w, r)
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS13}
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := platform.WritePrivateFile(path, data); err != nil {
			t.Fatal(err)
		}
		return path
	}
	c, err := NewRemote(server.URL, "bearer", RemoteTLS{
		ServerCAFile:    write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})),
		CertificateFile: write("client.pem", certPEM),
		PrivateKeyFile:  write("client.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h, _, err := c.OpenStrictDesktop(t.Context(), "m", strictRequest("isolated"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(t.Context()); err != nil || requests.Load() != 3 {
		t.Fatalf("mTLS requests=%d, close=%v", requests.Load(), err)
	}
}
