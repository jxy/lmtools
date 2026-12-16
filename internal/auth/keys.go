package auth

import (
	stdErrors "errors"
	"fmt"
	"lmtools/internal/constants"
	"lmtools/internal/errors"
	"net/http"
	"os"
	"strings"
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
	if path == "" {
		return "", errors.WrapError("validate API key file", stdErrors.New("no API key file specified"))
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return "", errors.WrapError("read API key file", err)
	}

	// Trim whitespace and newlines
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", errors.WrapError("validate API key", fmt.Errorf("API key file %s is empty or contains only whitespace", path))
	}

	return key, nil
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
