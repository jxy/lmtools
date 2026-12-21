package proxy

import (
	"encoding/json"
	"lmtools/internal/apifixtures"
	"lmtools/internal/constants"
	"lmtools/internal/modelcatalog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func getModelList(t *testing.T, config *Config) []byte {
	t.Helper()
	handler, cleanup := NewTestServer(t, config)
	defer cleanup()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

// The ALCF federated API lists its models at /models under the API's URL, in
// a schema that joins OpenAI's and Anthropic's. /v1/models serves it alike
// under either provider, with the context size from max_model_len, and knows
// every field: only a field outside both schemas is reported.
func TestModelsServesTheFederatedList(t *testing.T) {
	suite, err := apifixtures.LoadSuite()
	if err != nil {
		t.Fatal(err)
	}
	list, err := apifixtures.ReadCaseFile(suite.Root, "response-openai-vllm-reasoning", "captures/alcf-federated-models.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, config := range []*Config{
		{Provider: constants.ProviderOpenAI, ProviderKeySet: ProviderKeySet{OpenAIAPIKey: "token"}},
		{Provider: constants.ProviderAnthropic, ProviderKeySet: ProviderKeySet{AnthropicAPIKey: "token"}, AnthropicBearer: true},
	} {
		t.Run(config.Provider, func(t *testing.T) {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/federated/v1/models" || r.Header.Get("Authorization") != "Bearer token" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if requests.Add(1) == 1 {
					_, _ = w.Write(list)
					return
				}
				_, _ = w.Write([]byte(`{"object":"list","served_by":"gateway","data":[{"id":"m","max_input_tokens":4096,"max_output_tokens":512}]}`))
			}))
			defer upstream.Close()
			config.ProviderURL = upstream.URL + "/api/federated/v1"
			config.MaxRequestBodySize = fixtureMaxBodySize

			var body []byte
			logs := captureWarnLogs(t, func() { body = getModelList(t, config) })
			if strings.Contains(logs, "Unknown JSON fields") {
				t.Errorf("unexpected warnings:\n%s", logs)
			}

			// Check the field names independently of the catalog reader.
			var response struct {
				Data []struct {
					ID     string `json:"id"`
					Input  int64  `json:"max_input_tokens"`
					Output int64  `json:"max_output_tokens"`
				} `json:"data"`
			}
			if err := json.Unmarshal(body, &response); err != nil {
				t.Fatal(err)
			}
			if len(response.Data) != 50 || requests.Load() != 1 {
				t.Fatalf("%d models from %d requests, want 50 from 1", len(response.Data), requests.Load())
			}

			// lmc should recover every model's limits and capabilities.
			direct, err := modelcatalog.Parse(config.Provider, list)
			if err != nil {
				t.Fatal(err)
			}
			proxied, err := modelcatalog.Parse(config.Provider, body)
			if err != nil {
				t.Fatal(err)
			}
			if len(proxied) != len(direct) || len(direct) != len(response.Data) {
				t.Fatalf("got %d models through proxy, want %d", len(proxied), len(direct))
			}
			for i, item := range direct {
				wire := response.Data[i]
				if wire.ID != item.ID || wire.Input != item.MaxInputTokens || wire.Output != item.MaxOutputTokens {
					t.Fatalf("wrong limits on /v1/models: %+v, want %+v", wire, item)
				}
				if !reflect.DeepEqual(proxied[i], item) {
					t.Fatalf("%s differs through proxy:\n  got  %+v\n  want %+v", item.ID, proxied[i], item)
				}
			}

			logs = captureWarnLogs(t, func() { getModelList(t, config) })
			if !strings.Contains(logs, "models response (ignored): served_by\n") {
				t.Errorf("want a warning about served_by alone:\n%s", logs)
			}
		})
	}
}

// The presence of last_id and has_more doesn't tell us how the server
// accepts a cursor. Send the configured OpenAI URL exactly once.
func TestOpenAIModelsUsesOnlyTheConfiguredURL(t *testing.T) {
	for name, fields := range map[string]string{
		"more":        `"has_more":true,"first_id":"curie","last_id":"curie"`,
		"other types": `"has_more":"yes","last_id":7`,
	} {
		t.Run(name, func(t *testing.T) {
			const query = "view=full&after=ada"
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.RawQuery != query {
					t.Errorf("unexpected query %q", r.URL.RawQuery)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"object":"list",` + fields + `,"data":[{"id":"curie","created_at":1646126127}]}`))
			}))
			defer upstream.Close()
			body := getModelList(t, &Config{
				Provider:           constants.ProviderOpenAI,
				ProviderURL:        upstream.URL + "/v1",
				ModelsURL:          upstream.URL + "/v1/models?" + query,
				ProviderKeySet:     ProviderKeySet{OpenAIAPIKey: "token"},
				MaxRequestBodySize: fixtureMaxBodySize,
			})
			var response struct {
				Data []ModelItem `json:"data"`
			}
			if err := json.Unmarshal(body, &response); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 1 || len(response.Data) != 1 || response.Data[0].ID != "curie" || response.Data[0].Created != 1646126127 {
				t.Fatalf("%d requests, models = %+v", requests.Load(), response.Data)
			}
		})
	}
}
