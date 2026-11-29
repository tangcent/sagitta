package model_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/model"
)

func TestDiscoverModels(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		check    func(*testing.T, *http.Request)
	}{
		{
			name:     "deepseek",
			provider: "deepseek",
			check: func(t *testing.T, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer secret" {
					t.Fatalf("authorization header: %q", got)
				}
			},
		},
		{
			name:     "anthropic",
			provider: "anthropic",
			check: func(t *testing.T, r *http.Request) {
				if got := r.Header.Get("x-api-key"); got != "secret" {
					t.Fatalf("api key header: %q", got)
				}
				if got := r.Header.Get("anthropic-version"); got == "" {
					t.Fatal("missing anthropic-version header")
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/models" {
					t.Fatalf("path: %s", r.URL.Path)
				}
				tt.check(t, r)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"one"},{"id":"two"},{"id":"one"}]}`))
			}))
			defer srv.Close()
			got, err := model.DiscoverModels(context.Background(), tt.provider, srv.URL, "secret")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, []string{"one", "two"}) {
				t.Fatalf("models: %v", got)
			}
		})
	}
}

func TestDiscoverModelsDoesNotLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := model.DiscoverModels(context.Background(), "deepseek", srv.URL, "secret-token")
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error: %v", err)
	}
}
