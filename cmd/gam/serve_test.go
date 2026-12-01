package main

import "testing"

func TestListenLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "[::]:0", ":0", "localhost:0"} {
		ln, err := listenLoopback(addr)
		if err == nil {
			ln.Close()
			t.Fatalf("accepted disallowed listener %s", addr)
		}
	}
	ln, err := listenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}
