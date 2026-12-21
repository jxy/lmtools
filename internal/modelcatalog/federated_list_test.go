package modelcatalog

import (
	"reflect"
	"testing"
)

const federatedCapture = "alcf-federated-models.json"

// The ALCF federated list sends OpenAI's and Anthropic's fields in one
// entry, so it reads the same under either provider: the gateway's own
// owner, both creation times, and the context size from max_model_len.
func TestParseReadsTheFederatedListAlikeUnderBothProviders(t *testing.T) {
	asOpenAI := parseCapture(t, "openai", "response-openai-vllm-reasoning", federatedCapture)
	asAnthropic := parseCapture(t, "anthropic", "response-openai-vllm-reasoning", federatedCapture)
	if len(asOpenAI) != 50 {
		t.Fatalf("openai read %d models, want 50", len(asOpenAI))
	}
	if !reflect.DeepEqual(asOpenAI, asAnthropic) {
		for id, item := range asOpenAI {
			if !reflect.DeepEqual(item, asAnthropic[id]) {
				t.Errorf("%s:\n  openai    %+v\n  anthropic %+v", id, item, asAnthropic[id])
			}
		}
		t.Fatalf("openai read %d models and anthropic %d, and they differ", len(asOpenAI), len(asAnthropic))
	}

	ergo := asOpenAI["ergo"]
	ergo.Capabilities = nil
	want := Item{
		ID:              "ergo",
		Object:          "model",
		Created:         1796671793,
		OwnedBy:         "alcf",
		DisplayName:     "Ergo MXFP4",
		CreatedAt:       "2026-12-07T19:29:53.470633Z",
		MaxInputTokens:  1048576,
		MaxOutputTokens: 1048576,
	}
	if !reflect.DeepEqual(ergo, want) {
		t.Fatalf("ergo =\n  %+v\nwant\n  %+v", ergo, want)
	}

	// A model that is no chat model has null limits.
	embed := asOpenAI["Salesforce/SFR-Embedding-Mistral"]
	if embed.ID == "" || embed.MaxInputTokens != 0 || embed.MaxOutputTokens != 0 {
		t.Fatalf("embedding model = %+v, want no token limits", embed)
	}
	if got := Describe(embed).String(); got != "APIs embeddings" {
		t.Fatalf("Describe(embedding model) = %q", got)
	}
}

// The proxy names the two limits separately. The gateway supplies
// max_model_len for the context and max_tokens for the output.
func TestParseCatalogTokenLimits(t *testing.T) {
	data := []byte(`{"data":[
		{"id":"proxy","max_input_tokens":200000,"max_output_tokens":4096},
		{"id":"both","created":7,"created_at":"2026-01-02T00:00:00Z","max_input_tokens":200000,"max_model_len":4096,"max_tokens":8192,"max_output_tokens":1024},
		{"id":"gateway","created_at":"2026-01-02T00:00:00Z","owned_by":"alcf","max_model_len":32768,"max_tokens":8192}
	]}`)
	for _, provider := range []string{"openai", "anthropic"} {
		items, err := Parse(provider, data)
		if err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		want := []Item{
			{ID: "proxy", Object: "model", OwnedBy: provider, MaxInputTokens: 200000, MaxOutputTokens: 4096},
			{ID: "both", Object: "model", OwnedBy: provider, Created: 7, CreatedAt: "2026-01-02T00:00:00Z", MaxInputTokens: 200000, MaxOutputTokens: 8192},
			{ID: "gateway", Object: "model", OwnedBy: "alcf", Created: 1767312000, CreatedAt: "2026-01-02T00:00:00Z", MaxInputTokens: 32768, MaxOutputTokens: 8192},
		}
		if !reflect.DeepEqual(items, want) {
			t.Errorf("%s: items =\n  %+v\nwant\n  %+v", provider, items, want)
		}
	}
}

func TestParseAnthropicIgnoresUnsupportedExtensions(t *testing.T) {
	items, err := ParseAnthropic([]byte(`{"object":{},"data":[
		{"id":"ok","max_input_tokens":16384,"max_tokens":4096},
		{"id":"auto","max_model_len":"auto","max_output_tokens":[]},
		{"id":"invalid","max_model_len":4096.5,"max_output_tokens":1e30},
		{"id":"dated","created":"yesterday","created_at":"2026-01-02T00:00:00Z","owned_by":42,"object":false}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Item{
		{ID: "ok", Object: "model", OwnedBy: "anthropic", MaxInputTokens: 16384, MaxOutputTokens: 4096},
		{ID: "auto", Object: "model", OwnedBy: "anthropic"},
		{ID: "invalid", Object: "model", OwnedBy: "anthropic"},
		{ID: "dated", Object: "model", OwnedBy: "anthropic", Created: 1767312000, CreatedAt: "2026-01-02T00:00:00Z"},
	}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("items =\n  %+v\nwant\n  %+v", items, want)
	}
}

// Other servers of OpenAI's schema use the federated list's names for other
// values. Azure OpenAI sends created_at as Unix seconds, which is read as the
// creation time, and a value of a type no reader expects is left out; either
// way the list parses. A vLLM server's own list gives the context size in
// max_model_len, null when unknown.
func TestParseOpenAIReadsTheFederatedFieldsWhereTheirTypesFit(t *testing.T) {
	items, err := ParseOpenAI([]byte(`{"object":"list","has_more":"no","first_id":1,"last_id":2,"data":[
		{"id":"azure","object":"model","status":"succeeded","created_at":1646126127,"capabilities":{"inference":true}},
		{"id":"vllm","object":"model","created":1700000000,"owned_by":"vllm","root":"vllm","max_model_len":32768},
		{"id":"unsized","object":"model","max_model_len":null,"max_tokens":null},
		{"id":"odd","type":{"kind":"chat"},"created_at":false,"max_tokens":"many","max_model_len":[4096],"max_input_tokens":false,"max_output_tokens":"auto"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Item{
		{ID: "azure", Object: "model", Created: 1646126127, OwnedBy: "openai", Capabilities: map[string]interface{}{"inference": true}},
		{ID: "vllm", Object: "model", Created: 1700000000, OwnedBy: "vllm", MaxInputTokens: 32768},
		{ID: "unsized", Object: "model", OwnedBy: "openai"},
		{ID: "odd", Object: "model", OwnedBy: "openai"},
	}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("items =\n  %+v\nwant\n  %+v", items, want)
	}
}
