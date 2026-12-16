package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRestrictedClient(t *testing.T) {
	const messages = `{"model":"claude-test","messages":[{"role":"user","content":"Hi"}],"max_tokens":10`
	const responses = `{"model":"gpt-test","input":"Hi"`
	for _, tt := range []struct{ api, path, body string }{
		{"messages", "/v1/responses", responses + `}`},
		{"messages", "/v1/messages", messages + `,"container":"existing"}`},
		{"messages", "/v1/messages", messages + `,"mcp_servers":[{}]}`},
		{"messages", "/v1/messages", messages + `,"tools":[{"type":"web_search_20250305","name":"search"}]}`},
		{"responses", "/v1/messages", messages + `}`},
		{"responses", "/v1/responses", responses + `,"store":true}`},
		{"responses", "/v1/responses", responses + `,"conversation":"conv_1"}`},
		{"responses", "/v1/responses", responses + `,"background":true}`},
		{"responses", "/v1/responses", responses + `,"prompt":{"id":"p"}}`},
		{"responses", "/v1/responses", responses + `,"tools":[{"type":"file_search"}]}`},
		{"responses", "/v1/responses", `{"model":"gpt-test","input":[{"type":"item_reference","id":"i"}]}`},
	} {
		cfg := &Config{Provider: "argo", ArgoUser: "dummy", ClientAPI: tt.api, ProviderURL: "http://127.0.0.1:1"}
		srv, stop := NewTestServer(t, cfg)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body)))
		stop()
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d for %s", tt.api, tt.path, w.Code, tt.body)
		}
	}
}

func TestRestrictedResponsesPreserveInlineHistory(t *testing.T) {
	const input = `[{"type":"reasoning","encrypted_content":"opaque","id":"rs_1"},{"type":"message","role":"user","content":"Hi"}]`
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || string(req["store"]) != "false" || string(req["input"]) != input || req["conversation"] != nil {
			t.Errorf("unsafe or changed request: %v %v", req, err)
		}
		_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","model":"gpt-test","status":"completed","output":[]}`)
	}))
	defer provider.Close()
	srv, stop := NewTestServer(t, &Config{Provider: "argo", ArgoUser: "dummy", ClientAPI: "responses", ProviderURL: provider.URL})
	defer stop()
	for _, fields := range []string{"", `,"store":false`, `,"conversation":"old","Conversation":null`} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-test","input":`+input+fields+`}`)))
		if w.Code != http.StatusOK {
			t.Errorf("inline history got %d: %s", w.Code, w.Body)
		}
	}
}
