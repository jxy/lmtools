package main

import (
	"bytes"
	"lmtools/internal/apifixtures"
	"lmtools/internal/modelcatalog"
	"testing"
)

// -list-models prints a model's features under it when the provider
// describes them, as the ALCF gateway does, and the bare list otherwise.
func TestDisplayModelsShowsDescribedFeatures(t *testing.T) {
	suite, err := apifixtures.LoadSuite()
	if err != nil {
		t.Fatal(err)
	}
	data, err := apifixtures.ReadCaseFile(suite.Root, "response-openai-vllm-reasoning", "captures/minerva-models.json")
	if err != nil {
		t.Fatal(err)
	}
	items, err := modelcatalog.Parse("openai", data)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	displayModels(&out, "openai", items[:2])
	want := "Available OpenAI models:\n" +
		"  beam-1.0-bf16 (Beam 1.0 BF16)\n" +
		"    context 1048576 tokens; input text; thinking; effort minimal, low, medium, high, xhigh, max (default max); tools; APIs chat_completions, responses, messages\n" +
		"  inkling-bf16 (Inkling BF16)\n" +
		"    context 1048576 tokens; input text, image; thinking; effort none, minimal, low, medium, high, xhigh, max (default high); tools; APIs chat_completions, responses, messages\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}

	out.Reset()
	displayModels(&out, "openai", []modelcatalog.Item{{ID: "gpt-5"}})
	if out.String() != "Available OpenAI models:\n  gpt-5\n" {
		t.Fatalf("undescribed model:\n%s", out.String())
	}
}

func federatedModelList(t *testing.T) []byte {
	t.Helper()
	suite, err := apifixtures.LoadSuite()
	if err != nil {
		t.Fatal(err)
	}
	data, err := apifixtures.ReadCaseFile(suite.Root, "response-openai-vllm-reasoning", "captures/alcf-federated-models.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The ALCF federated list has the context size in max_model_len, repeated as
// max_tokens, and repeats the ID as the display name of most models, which
// is then shown once.
func TestDisplayModelsShowsTheFederatedList(t *testing.T) {
	data := federatedModelList(t)
	for provider, name := range map[string]string{"openai": "OpenAI", "anthropic": "Anthropic"} {
		items, err := modelcatalog.Parse(provider, data)
		if err != nil {
			t.Fatal(err)
		}
		var shown []modelcatalog.Item
		for _, item := range items {
			switch item.ID {
			case "ergo", "openai/gpt-oss-120b", "google/embeddinggemma-300m":
				shown = append(shown, item)
			}
		}
		var out bytes.Buffer
		displayModels(&out, provider, shown)
		want := "Available " + name + " models:\n" +
			"  ergo (Ergo MXFP4)\n" +
			"    context 1048576 tokens; output 1048576 tokens; input text; thinking; tools; APIs chat_completions, responses, messages\n" +
			"  google/embeddinggemma-300m\n" +
			"    APIs embeddings\n" +
			"  openai/gpt-oss-120b\n" +
			"    context 131072 tokens; output 131072 tokens; input text; thinking; effort low, medium, high (default medium); tools; APIs chat_completions, messages, responses\n"
		if out.String() != want {
			t.Fatalf("%s output:\n%s\nwant:\n%s", provider, out.String(), want)
		}
	}
}
