package proxy

import (
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// A different listener on a loopback port must receive no HTTP bytes,
// including when the client reconnects and when inspection is unavailable.
func TestSSHForwardChecksEachPeer(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h, err := NewServer(&Config{Provider: "argo", ProviderURL: "http://" + ln.Addr().String(), RequireSSHForward: true})
	if err != nil {
		t.Fatal(err)
	}
	client := h.(*ProxyMiddleware).next.(*Server).client.GetHTTPClient()
	client.Timeout = 7 * time.Second
	for i := range 2 {
		if i == 1 {
			t.Setenv("PATH", t.TempDir())
		}
		received := make(chan error, 1)
		go func() {
			c, e := ln.Accept()
			if e == nil {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(6 * time.Second))
				var b [1]byte
				_, e = c.Read(b[:])
			}
			received <- e
		}()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String()+"/v1/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer dummy")
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			t.Fatal("accepted non-SSH forward")
		}
		select {
		case e := <-received:
			if e != io.EOF {
				t.Fatalf("expected close before any bytes, got %v", e)
			}
		case <-time.After(7 * time.Second):
			t.Fatal("forward check did not finish")
		}
	}
	if c, err := dialSSHForward(t.Context(), "tcp", "localhost:8888"); err == nil {
		c.Close()
		t.Fatal("accepted DNS name")
	}
}
