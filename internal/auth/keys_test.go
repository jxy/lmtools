package auth

import (
	"lmtools/internal/constants"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadProviderKeyFileAppliesProviderCredentials(t *testing.T) {
	tests := []struct {
		name       string
		provider   string
		wantHeader string
		wantValue  string
	}{
		{
			name:       "openai",
			provider:   constants.ProviderOpenAI,
			wantHeader: "Authorization",
			wantValue:  "Bearer shared-key",
		},
		{
			name:       "anthropic",
			provider:   constants.ProviderAnthropic,
			wantHeader: "x-api-key",
			wantValue:  "shared-key",
		},
		{
			name:       "google",
			provider:   constants.ProviderGoogle,
			wantHeader: "x-goog-api-key",
			wantValue:  "shared-key",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			providerKey, err := LoadProviderKeyFile(tt.provider, writeAuthTestKeyFile(t, "shared-key"))
			if err != nil {
				t.Fatalf("LoadProviderKeyFile() error = %v", err)
			}
			req, err := http.NewRequest(http.MethodPost, "https://example.test/v1", nil)
			if err != nil {
				t.Fatalf("http.NewRequest() error = %v", err)
			}
			SetProviderHeaders(req, providerKey.Provider, providerKey.Value)
			if got := req.Header.Get(tt.wantHeader); got != tt.wantValue {
				t.Fatalf("%s = %q, want %q", tt.wantHeader, got, tt.wantValue)
			}
		})
	}
}

func TestProviderKeySetRoutesKeyToSelectedProvider(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		want     ProviderKeySet
	}{
		{
			name:     "openai",
			provider: constants.ProviderOpenAI,
			want:     ProviderKeySet{OpenAIAPIKey: "shared-key"},
		},
		{
			name:     "anthropic",
			provider: constants.ProviderAnthropic,
			want:     ProviderKeySet{AnthropicAPIKey: "shared-key"},
		},
		{
			name:     "google",
			provider: constants.ProviderGoogle,
			want:     ProviderKeySet{GoogleAPIKey: "shared-key"},
		},
		{
			name:     "argo",
			provider: constants.ProviderArgo,
			want:     ProviderKeySet{ArgoAPIKey: "shared-key"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			providerKey, err := LoadProviderKeyFile(tt.provider, writeAuthTestKeyFile(t, "shared-key"))
			if err != nil {
				t.Fatalf("LoadProviderKeyFile() error = %v", err)
			}
			if got := providerKey.Set(); got != tt.want {
				t.Fatalf("ProviderKey.Set() = %#v, want %#v", got, tt.want)
			}
			if got := providerKey.Set().KeyForProvider(tt.provider); got != "shared-key" {
				t.Fatalf("KeyForProvider(%q) = %q, want shared-key", tt.provider, got)
			}
		})
	}
}

func TestLoadProviderKeyFileRejectsUnknownProvider(t *testing.T) {
	_, err := LoadProviderKeyFile("unknown", writeAuthTestKeyFile(t, "shared-key"))
	if err == nil {
		t.Fatal("LoadProviderKeyFile() succeeded for unknown provider")
	}
}

func TestSetProviderHeadersGoogleUsesHeader(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:generateContent", nil)
	if err != nil {
		t.Fatalf("http.NewRequest() error = %v", err)
	}

	SetProviderHeaders(req, constants.ProviderGoogle, "test-google-key")

	if got := req.Header.Get("x-goog-api-key"); got != "test-google-key" {
		t.Fatalf("x-goog-api-key = %q, want test-google-key", got)
	}
	if got := req.URL.RawQuery; got != "" {
		t.Fatalf("RawQuery = %q, want empty", got)
	}
}

func writeAuthTestKeyFile(t *testing.T, key string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	return path
}

func TestSetRequestHeadersAsksForUncompressedStreams(t *testing.T) {
	for _, stream := range []bool{true, false} {
		req, err := http.NewRequest(http.MethodPost, "https://example.test/v1", nil)
		if err != nil {
			t.Fatalf("http.NewRequest() error = %v", err)
		}
		SetRequestHeaders(req, true, stream)
		want, wantAccept := "", ""
		if stream {
			want, wantAccept = "identity", "text/event-stream"
		}
		if got := req.Header.Get("Accept-Encoding"); got != want {
			t.Fatalf("stream=%v: Accept-Encoding = %q, want %q", stream, got, want)
		}
		if got := req.Header.Get("Accept"); got != wantAccept {
			t.Fatalf("stream=%v: Accept = %q, want %q", stream, got, wantAccept)
		}
	}
}

func TestProviderErrorBody(t *testing.T) {
	for _, provider := range []string{"anthropic", "openai", "argo", "google"} {
		req, err := http.NewRequest("POST", "https://provider.invalid", nil)
		if err != nil {
			t.Fatal(err)
		}
		SetProviderHeaders(req, provider, "fixture&key")
		resp := &http.Response{StatusCode: 401, Request: req}
		for _, body := range []string{"refused fixture&key", `{"error":"refused fixture\u0026key"}`, `{"error":{"message":"refused fi\u0078ture&key"}}`} {
			if got := string(ProviderErrorBody(resp, []byte(body))); got != `{"error":{"message":"Provider error details withheld"}}` {
				t.Error(provider, "error exposed credential")
			}
		}
		const ordinary = `{"error":"invalid request"}`
		if got := string(ProviderErrorBody(resp, []byte(ordinary))); got != ordinary {
			t.Error(provider, "ordinary error changed")
		}
		resp.StatusCode = 200
		if got := string(ProviderErrorBody(resp, []byte("fixture&key"))); got != "fixture&key" {
			t.Error(provider, "successful reply changed")
		}
	}
}

func TestCredentialEchoAfterSuccessfulHTTPStatus(t *testing.T) {
	req, err := http.NewRequest("POST", "https://provider.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	SetProviderHeaders(req, "openai", "fixture&key")
	resp := &http.Response{StatusCode: http.StatusOK, Request: req}
	for _, data := range []string{
		`{"error":{"message":"fixture&key"}}`,
		`{"type":"response.failed","response":{"error":{"message":"fi\u0078ture&key"}}}`,
		`{"\u0065rror":"fixture&key"}`,
	} {
		if !ProviderErrorEvent(req, "", data) || string(ProviderErrorBody(resp, []byte(data))) == data {
			t.Fatal("missed provider error")
		}
	}
	for _, data := range []string{`{"error":null,"text":"fixture&key"}`, `{"error":{"message":"quota"}}`} {
		if ProviderErrorEvent(req, "", data) || string(ProviderErrorBody(resp, []byte(data))) != data {
			t.Fatal("changed unrelated data")
		}
	}
	if !ProviderErrorEvent(req, "error", `{"message":"fixture\u0026key"}`) {
		t.Fatal("missed explicit error event")
	}
}
