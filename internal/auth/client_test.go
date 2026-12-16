package auth

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRequireClientKey(t *testing.T) {
	for _, tt := range []struct {
		api, auth []string
		ok        bool
	}{
		{nil, nil, false},
		{[]string{"wrong"}, nil, false},
		{nil, []string{"Basic test"}, false},
		{nil, []string{"Bearer test", "Bearer test"}, false},
		{[]string{"test", "test"}, nil, false},
		{[]string{"wrong"}, []string{"Bearer test"}, false},
		{[]string{"test"}, []string{"Bearer wrong"}, false},
		{[]string{"test"}, nil, true},
		{nil, []string{"Bearer test"}, true},
		{[]string{"test"}, []string{"bearer test"}, true},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header["X-Api-Key"], req.Header["Authorization"] = tt.api, tt.auth
		w := httptest.NewRecorder()
		RequireClientKey(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
				t.Fatal("client key reached downstream handler")
			}
			w.WriteHeader(http.StatusNoContent)
		}), "test").ServeHTTP(w, req)
		if (tt.ok && w.Code != 204) || (!tt.ok && w.Code != 401) {
			t.Fatalf("%+v: %d", tt, w.Code)
		}
	}
}

func TestRejectBeforeReadingUnauthenticatedBody(t *testing.T) {
	s := httptest.NewServer(RequireClientKey(http.NotFoundHandler(), "fixture"))
	defer s.Close()
	conn, err := net.DialTimeout("tcp", s.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(conn, "POST /v1/messages HTTP/1.1\r\nHost: localhost\r\nContent-Length: 128\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 401 || !resp.Close {
		t.Fatalf("got %d, close %t", resp.StatusCode, resp.Close)
	}
}
