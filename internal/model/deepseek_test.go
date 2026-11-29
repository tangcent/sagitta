package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

var dsSchema = json.RawMessage(`{"type":"object","required":["summary"],"properties":{"summary":{"type":"string"}}}`)

func dsServer(t *testing.T, replies ...string) (*httptest.Server, *[]map[string]any) {
	var reqs []map[string]any
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, `{"error":{"message":"bad auth or path"}}`, 401)
			return
		}
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		reqs = append(reqs, m)
		i := int(n.Add(1)) - 1
		reply := replies[len(replies)-1]
		if i < len(replies) {
			reply = replies[i]
		}
		w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func dsReply(content, finish string) string {
	b, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}, "finish_reason": finish}},
		"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 20},
	})
	return string(b)
}

func newDS(t *testing.T, url string) *DeepSeek {
	t.Setenv("SAGITTA_TEST_DS_KEY", "test-key")
	d, err := NewDeepSeek("ds", DeepSeekConfig{APIKeyRef: "env:SAGITTA_TEST_DS_KEY", BaseURL: url})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDeepSeekRequestShape(t *testing.T) {
	srv, reqs := dsServer(t, dsReply(`{"summary":"ok"}`, "stop"))
	resp, err := newDS(t, srv.URL).Complete(context.Background(), Request{Instructions: "Summarize.", Input: json.RawMessage(`{"a":1}`), OutputSchema: dsSchema, ValidationError: "missing summary"})
	if err != nil || resp.Text != `{"summary":"ok"}` || resp.Usage != (Usage{InputTokens: 100, OutputTokens: 20, Known: true}) {
		t.Fatalf("got %+v %v", resp, err)
	}
	m := (*reqs)[0]
	if m["model"] != DefaultDeepSeekModel || m["reasoning_effort"] != "none" || m["response_format"].(map[string]any)["type"] != "json_object" || m["max_tokens"].(float64) != 8192 {
		t.Fatalf("request: %v", m)
	}
	msgs := m["messages"].([]any)
	sys := msgs[0].(map[string]any)["content"].(string)
	user := msgs[1].(map[string]any)["content"].(string)
	if !strings.Contains(sys, "json") || !strings.Contains(sys, `"summary"`) || !strings.Contains(user, `{"a":1}`) || !strings.Contains(user, "missing summary") {
		t.Fatalf("messages: %q / %q", sys, user)
	}
}

func TestDeepSeekRetriesBlankReply(t *testing.T) {
	srv, reqs := dsServer(t, dsReply("   ", "stop"), dsReply(`{"summary":"ok"}`, "stop"))
	resp, err := newDS(t, srv.URL).Complete(context.Background(), Request{Instructions: "x", Input: json.RawMessage(`{}`), OutputSchema: dsSchema})
	if err != nil || len(*reqs) != 2 || resp.Usage.InputTokens != 200 {
		t.Fatalf("got %+v %v after %d calls", resp, err, len(*reqs))
	}
	srv2, _ := dsServer(t, dsReply("", "stop"))
	if _, err := newDS(t, srv2.URL).Complete(context.Background(), Request{Instructions: "x", Input: json.RawMessage(`{}`), OutputSchema: dsSchema}); err == nil {
		t.Fatal("blank replies accepted")
	}
}

func TestDeepSeekErrors(t *testing.T) {
	for _, tc := range []struct{ reply, want string }{
		{dsReply(`{"summary":"o`, "length"), "token limit"},
		{dsReply("", "content_filter"), "content filter"},
	} {
		srv, _ := dsServer(t, tc.reply)
		_, err := newDS(t, srv.URL).Complete(context.Background(), Request{Instructions: "x", Input: json.RawMessage(`{}`), OutputSchema: dsSchema})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want %q, got %v", tc.want, err)
		}
	}
	t.Setenv("SAGITTA_TEST_DS_KEY", "wrong")
	srv, _ := dsServer(t, dsReply("{}", "stop"))
	d, _ := NewDeepSeek("ds", DeepSeekConfig{APIKeyRef: "env:SAGITTA_TEST_DS_KEY", BaseURL: srv.URL})
	_, err := d.Complete(context.Background(), Request{Instructions: "x", Input: json.RawMessage(`{}`), OutputSchema: dsSchema})
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("auth error: %v", err)
	}
	if _, err := NewDeepSeek("ds", DeepSeekConfig{APIKeyRef: "env:SAGITTA_UNSET_DS_KEY"}); err == nil || !strings.Contains(err.Error(), "env:SAGITTA_UNSET_DS_KEY") {
		t.Fatalf("missing key: %v", err)
	}
}

func TestDeepSeekMarksRejectedRequests(t *testing.T) {
	t.Setenv("SAGITTA_TEST_DS_KEY", "k")
	for code, want := range map[int]bool{400: true, 422: true, 429: false, 500: false, 403: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			w.Write([]byte(`{"error":{"message":"nope"}}`))
		}))
		d, err := NewDeepSeek("ds", DeepSeekConfig{APIKeyRef: "env:SAGITTA_TEST_DS_KEY", BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.Complete(context.Background(), Request{OutputSchema: json.RawMessage(`{"type":"object"}`)})
		srv.Close()
		if err == nil || errors.Is(err, ErrRequestRejected) != want {
			t.Fatalf("HTTP %d: rejected=%v, want %v (%v)", code, errors.Is(err, ErrRequestRejected), want, err)
		}
		if !strings.Contains(err.Error(), fmt.Sprintf("returned %d", code)) {
			t.Fatalf("HTTP %d: message changed: %v", code, err)
		}
	}
}
