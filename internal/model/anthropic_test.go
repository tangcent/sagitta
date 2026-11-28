package model

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPISchemaAdaptsUnsupportedKeywords(t *testing.T) {
	in := json.RawMessage(`{"type":"object","required":["a"],"properties":{
		"a":{"type":"string","maxLength":20},
		"b":{"type":"array","minItems":2,"items":{"type":"object","properties":{"c":{"type":"boolean"}}}}}}`)
	m, err := APISchema(in)
	if err != nil {
		t.Fatal(err)
	}
	props := m["properties"].(map[string]any)
	a := props["a"].(map[string]any)
	b := props["b"].(map[string]any)
	item := b["items"].(map[string]any)
	if m["additionalProperties"] != false || item["additionalProperties"] != false {
		t.Errorf("additionalProperties not forced false: %v", m)
	}
	if _, ok := a["maxLength"]; ok || !strings.Contains(a["description"].(string), "20 characters") {
		t.Errorf("maxLength not moved to description: %v", a)
	}
	if _, ok := b["minItems"]; ok {
		t.Errorf("minItems 2 kept: %v", b)
	}
}

func TestAnthropicRequestShape(t *testing.T) {
	var body map[string]any
	var header http.Header
	reply := `{"summary":"ok","needs_action":false}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5",
			"content":     []any{map[string]any{"type": "text", "text": reply}},
			"stop_reason": "end_turn", "usage": map[string]any{"input_tokens": 42, "output_tokens": 7}}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	t.Setenv("SAGITTA_TEST_KEY", "sk-test-not-real")
	p, err := NewAnthropic("claude", AnthropicConfig{Effort: "low", APIKeyRef: "env:SAGITTA_TEST_KEY", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.Complete(context.Background(), Request{
		Instructions: "Summarize.", Input: json.RawMessage(`{"comments":[1]}`),
		OutputSchema:    json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string","maxLength":500},"needs_action":{"type":"boolean"}}}`),
		ValidationError: "missing summary",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != reply || !resp.Usage.Known || resp.Usage.InputTokens != 42 || resp.Usage.OutputTokens != 7 {
		t.Fatalf("response: %+v", resp)
	}
	if body["model"] != DefaultAnthropicModel || body["fallbacks"] != "default" {
		t.Errorf("model/fallbacks: %v %v", body["model"], body["fallbacks"])
	}
	if !strings.Contains(header.Get("anthropic-beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("beta header: %q", header.Get("anthropic-beta"))
	}
	if header.Get("Authorization") != "Bearer sk-test-not-real" {
		t.Error("the key from the env: reference was not sent")
	}
	oc := body["output_config"].(map[string]any)
	format := oc["format"].(map[string]any)
	sch := format["schema"].(map[string]any)
	if oc["effort"] != "low" || format["type"] != "json_schema" || sch["additionalProperties"] != false {
		t.Errorf("output_config: %v", oc)
	}
	msgs := body["messages"].([]any)
	text := msgs[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `{"comments":[1]}`) || !strings.Contains(text, "missing summary") {
		t.Errorf("user message: %q", text)
	}
	if _, ok := body["thinking"]; ok {
		t.Error("thinking should be left to the model default")
	}
}

func TestAnthropicRefusalIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber"},"usage":{"input_tokens":5,"output_tokens":0}}`)
	}))
	defer srv.Close()
	t.Setenv("SAGITTA_TEST_KEY", "x")
	p, _ := NewAnthropic("claude", AnthropicConfig{APIKeyRef: "env:SAGITTA_TEST_KEY", BaseURL: srv.URL})
	resp, err := p.Complete(context.Background(), Request{Instructions: "x", Input: json.RawMessage(`{}`), OutputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)})
	if err == nil || !strings.Contains(err.Error(), "declined") || !resp.Usage.Known {
		t.Fatalf("refusal: %v %+v", err, resp)
	}
}

func TestMissingCredentialNamesOnlyTheReference(t *testing.T) {
	_, err := NewAnthropic("claude", AnthropicConfig{APIKeyRef: "env:SAGITTA_TEST_UNSET_KEY"})
	if err == nil || !strings.Contains(err.Error(), "env:SAGITTA_TEST_UNSET_KEY") {
		t.Fatalf("got %v", err)
	}
}
