package core

import (
	"strings"
	"testing"
)

func TestMessagesBlocksKeepTheirDeltasAfterReset(t *testing.T) {
	s := new(AnthropicStreamState)
	for _, event := range []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"a","signature":"b"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"cd"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"ef"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"first"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" text"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":"second"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":" text"}}`,
	} {
		if _, _, _, err := s.ParseLine("data: " + event); err != nil {
			t.Fatal(err)
		}
	}
	b := s.Blocks()
	if len(b) != 3 || b[1].(TextBlock).Text != "first text" || b[2].(TextBlock).Text != "second text" {
		t.Fatalf("%+v", b)
	}
	thought := b[0].(ReasoningBlock)
	if thought.Text != "acd" || thought.Signature != "bef" || !strings.Contains(string(thought.Raw), `"signature":"bef"`) {
		t.Fatal(thought)
	}
}

func BenchmarkMessagesBlockGrowth(b *testing.B) {
	const size = 4096
	const delta = `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"abcdefgh"}}`
	b.ReportAllocs()
	b.SetBytes(size * 8)
	for b.Loop() {
		s := new(AnthropicStreamState)
		if _, _, _, err := s.ParseLine(`data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}`); err != nil {
			b.Fatal(err)
		}
		for range size {
			if _, _, _, err := s.ParseLine(delta); err != nil {
				b.Fatal(err)
			}
		}
		if len(s.Blocks()[0].(TextBlock).Text) != size*8 {
			b.Fatal("incomplete text")
		}
	}
}
