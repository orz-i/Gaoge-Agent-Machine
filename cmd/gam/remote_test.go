package main

import "testing"

func TestRemoteListenerPolicy(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "[::]:0", "192.0.2.1:0", "localhost:0"} {
		ln, err := listenPrivateTLS(addr)
		if err == nil {
			closeTestResource(t, ln)
			t.Fatalf("accepted non-private explicit address %s", addr)
		}
	}
	ln, err := listenPrivateTLS("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, ln)
	if _, err = loadRemoteTLS("missing", "", ""); err == nil {
		t.Fatal("partial TLS configuration accepted")
	}
}
