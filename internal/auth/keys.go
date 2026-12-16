package auth

import (
	"bytes"
	"encoding/json"
	stdErrors "errors"
	"fmt"
	"io"
	"lmtools/internal/constants"
	"lmtools/internal/errors"
	"net/http"
	"os"
	"strings"
	"syscall"
)

type ProviderKey struct {
	Provider string
	Value    string
}

type ProviderKeySet struct {
	AnthropicAPIKey string
	OpenAIAPIKey    string
	GoogleAPIKey    string
	ArgoAPIKey      string
}

// ReadKeyFile reads an API key from a file and returns it trimmed
func ReadKeyFile(path string) (string, error) {
	key, _, err := readKeyFile(path, false)
	return key, err
}

// Return metadata for the same descriptor as the credential. A rename
// during a read must not associate the key with another file's version.
func readKeyFile(path string, reload bool) (string, os.FileInfo, error) {
	if path == "" {
		return "", nil, errors.WrapError("validate API key file", stdErrors.New("no API key file specified"))
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, errors.WrapError("read API key file", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() && (reload || info.Mode()&os.ModeNamedPipe == 0) {
		return "", nil, fmt.Errorf("invalid API key file type")
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", nil, errors.WrapError("read API key file", err)
	}
	if len(data) > limit {
		return "", nil, fmt.Errorf("API key file exceeds %d bytes", limit)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", nil, errors.WrapError("validate API key", fmt.Errorf("API key file %s is empty or contains only whitespace", path))
	}
	if strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", nil, fmt.Errorf("API key contains control characters")
	}
	return key, info, nil
}

func NewProviderKey(provider, value string) (ProviderKey, error) {
	normalized := constants.NormalizeProvider(provider)
	if !constants.IsValidProvider(normalized) {
		return ProviderKey{}, fmt.Errorf("unknown provider: %s", provider)
	}
	if strings.TrimSpace(value) == "" {
		return ProviderKey{}, errors.WrapError("validate API key", stdErrors.New("API key is empty"))
	}
	return ProviderKey{Provider: normalized, Value: value}, nil
}

func LoadProviderKeyFile(provider, path string) (ProviderKey, error) {
	key, err := ReadKeyFile(path)
	if err != nil {
		return ProviderKey{}, err
	}
	return NewProviderKey(provider, key)
}

func (k ProviderKey) Set() ProviderKeySet {
	switch k.Provider {
	case constants.ProviderAnthropic:
		return ProviderKeySet{AnthropicAPIKey: k.Value}
	case constants.ProviderOpenAI:
		return ProviderKeySet{OpenAIAPIKey: k.Value}
	case constants.ProviderGoogle:
		return ProviderKeySet{GoogleAPIKey: k.Value}
	case constants.ProviderArgo:
		return ProviderKeySet{ArgoAPIKey: k.Value}
	default:
		return ProviderKeySet{}
	}
}

func (s ProviderKeySet) KeyForProvider(provider string) string {
	switch constants.NormalizeProvider(provider) {
	case constants.ProviderAnthropic:
		return s.AnthropicAPIKey
	case constants.ProviderOpenAI:
		return s.OpenAIAPIKey
	case constants.ProviderGoogle:
		return s.GoogleAPIKey
	case constants.ProviderArgo:
		return s.ArgoAPIKey
	default:
		return ""
	}
}

// ProviderRedirect keeps prompts and credentials (including custom key
// headers) on the configured origin. Return the original redirect response
// to the caller if the destination is outside that boundary.
func ProviderRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return stdErrors.New("stopped after 10 redirects")
	}
	origin := via[0].URL
	if req.URL.User != nil || !strings.EqualFold(req.URL.Scheme, origin.Scheme) || !strings.EqualFold(req.URL.Host, origin.Host) {
		return http.ErrUseLastResponse
	}
	return nil
}

// ProviderErrorBody suppresses an HTTP error that echoes a credential
// from this exact request. Key rotation may already have replaced it.
// Preserve unrelated provider bodies byte for byte.
func ProviderErrorBody(resp *http.Response, body []byte) []byte {
	if resp.Request == nil {
		return body
	}
	failed := resp.StatusCode < 200 || resp.StatusCode >= 300
	if (failed || providerFailure(body)) && echoesCredential(resp.Request.Header, body) {
		return []byte(`{"error":{"message":"Provider error details withheld"}}`)
	}
	return body
}

// ProviderErrorEvent detects credential echoes in a failed stream event.
// Inspect only failures. Successful model text can legitimately name a user.
func ProviderErrorEvent(req *http.Request, event, data string) bool {
	if req == nil {
		return false
	}
	if event != "error" && event != "response.failed" && !providerFailure([]byte(data)) {
		return false
	}
	return echoesCredential(req.Header, []byte(data))
}

func providerFailure(body []byte) bool {
	if !bytes.Contains(body, []byte(`"error"`)) && !bytes.Contains(body, []byte(`"response.failed"`)) &&
		!bytes.Contains(body, []byte(`"failed"`)) && !bytes.Contains(body, []byte(`\u`)) {
		return false
	}
	var msg struct {
		Type, Status string
		Error        json.RawMessage
	}
	if json.Unmarshal(body, &msg) != nil {
		return false
	}
	return msg.Type == "error" || msg.Type == "response.failed" || msg.Status == "failed" || len(msg.Error) > 0 && string(msg.Error) != "null"
}

func echoesCredential(h http.Header, body []byte) bool {
	bearer, _ := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	keys := [...]string{bearer, h.Get("X-Api-Key"), h.Get("X-Goog-Api-Key")}
	if keys == [3]string{} {
		return false
	}
	for _, key := range keys {
		if key != "" && bytes.Contains(body, []byte(key)) {
			return true
		}
	}
	// A JSON sender can escape any character, including ordinary letters.
	// Only inspect decoded strings when there are escapes to resolve.
	if bytes.IndexByte(body, '\\') < 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		s, ok := tok.(string)
		if !ok {
			continue
		}
		for _, key := range keys {
			if key != "" && strings.Contains(s, key) {
				return true
			}
		}
	}
}

// SetProviderHeaders sets authentication and required headers for a provider
func SetProviderHeaders(req *http.Request, provider string, apiKey string) {
	switch provider {
	case constants.ProviderOpenAI:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	case constants.ProviderAnthropic:
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		// Always set version header for Anthropic
		req.Header.Set("anthropic-version", "2023-06-01")
	case constants.ProviderGoogle:
		if apiKey != "" {
			req.Header.Set("x-goog-api-key", apiKey)
		}
	case constants.ProviderArgo:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
			req.Header.Set("x-api-key", apiKey)
		}
	}
}

// SetAnthropicBearer adds Authorization: Bearer beside x-api-key, for an
// Anthropic-compatible server that reads only the bearer header, such as the
// ALCF inference gateway. -anthropic-bearer asks for it.
func SetAnthropicBearer(req *http.Request, apiKey string) {
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
}

// SetRequestHeaders sets common headers based on request type.
//
// A streamed response is asked for uncompressed from every provider. A
// compressed event stream reaches the client only when the server's compressor
// flushes, and Argo's flushes at the end of the response, so a request that
// let Go's transport offer gzip showed nothing until the answer was complete.
// The header used to depend on the provider being "argo", which native Argo
// routes never pass: their requests name the wire, anthropic or openai.
func SetRequestHeaders(req *http.Request, isJSON bool, stream bool) {
	if isJSON && req.Method != "GET" {
		req.Header.Set("Content-Type", "application/json")
	}

	if stream {
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Accept-Encoding", "identity")
	}
}
