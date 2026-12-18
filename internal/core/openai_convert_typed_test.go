package core

import (
	"testing"
)

func TestConvertBlocksToOpenAIContentTyped_TextOnly(t *testing.T) {
	blocks := []Block{TextBlock{Text: "Hello"}}
	content, toolCalls := ConvertBlocksToOpenAIContentTyped(blocks)

	if content.Text == nil || *content.Text != "Hello" {
		t.Errorf("expected text 'Hello', got %+v", content.Text)
	}
	if len(content.Contents) != 0 {
		t.Errorf("expected no multimodal contents, got %d", len(content.Contents))
	}
	if len(toolCalls) != 0 {
		t.Errorf("expected no tool calls, got %d", len(toolCalls))
	}
}

func TestChatRunSettingsStayOnTheirOwnLine(t *testing.T) {
	for _, tc := range []struct {
		blocks []Block
		want   string
	}{
		{UserMessageBlocks("question", nil, "settings"), "settings\nquestion"},
		{WithRunFacts([]Block{TextBlock{Text: "saved question"}}, "new settings"), "saved question\nnew settings"},
		{[]Block{TextBlock{Text: "hel"}, TextBlock{Text: "lo"}}, "hello"},
	} {
		content, _ := ConvertBlocksToOpenAIContentTyped(tc.blocks)
		if content.Text == nil {
			t.Fatalf("missing text, want %q", tc.want)
		}
		if *content.Text != tc.want {
			t.Errorf("got %q, want %q", *content.Text, tc.want)
		}
	}
}

func TestConvertBlocksToOpenAIContentTyped_Multimodal(t *testing.T) {
	blocks := []Block{
		TextBlock{Text: "See this"},
		ImageBlock{URL: "https://example.com/img.png", Detail: "high"},
	}
	content, toolCalls := ConvertBlocksToOpenAIContentTyped(blocks)

	if content.Text != nil {
		t.Errorf("expected Text=nil for multimodal, got %+v", *content.Text)
	}
	if len(content.Contents) != 2 {
		t.Fatalf("expected 2 content items, got %d", len(content.Contents))
	}
	if content.Contents[0].Type != "text" || content.Contents[0].Text != "See this" {
		t.Errorf("first content should be text 'See this', got %+v", content.Contents[0])
	}
	if content.Contents[1].Type != "image_url" || content.Contents[1].ImageURL == nil || content.Contents[1].ImageURL.URL != "https://example.com/img.png" || content.Contents[1].ImageURL.Detail != "high" {
		t.Errorf("second content should be image_url with URL+detail, got %+v", content.Contents[1])
	}
	if len(toolCalls) != 0 {
		t.Errorf("expected no tool calls, got %d", len(toolCalls))
	}
}

func TestConvertBlocksToOpenAIContentTyped_EmptyBlocks(t *testing.T) {
	var blocks []Block
	content, toolCalls := ConvertBlocksToOpenAIContentTyped(blocks)

	if content.Text != nil || len(content.Contents) != 0 {
		t.Errorf("expected empty union (Text=nil, Contents=0), got %+v", content)
	}
	if len(toolCalls) != 0 {
		t.Errorf("expected no tool calls, got %d", len(toolCalls))
	}
}
