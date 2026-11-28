// Package testutil holds helpers shared by Sagitta's tests.
package testutil

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/workflow"
)

// RepoRoot returns the repository root.
func RepoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

// Fixture is a review-request source file the test can rewrite.
type Fixture struct{ Path string }

// Set replaces the fixture's items.
func (f Fixture) Set(t *testing.T, items ...map[string]any) {
	t.Helper()
	if items == nil {
		items = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"items": items})
	if err := os.WriteFile(f.Path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ReviewRequests loads examples/review-requests/workflow.json with its
// fixture path pointing at a fresh, empty fixture in dir.
func ReviewRequests(t *testing.T, dir string) (workflow.Definition, Fixture) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(RepoRoot(), "examples", "review-requests", "workflow.json"))
	if err != nil {
		t.Fatal(err)
	}
	fx := Fixture{Path: filepath.Join(dir, "reviews.json")}
	fx.Set(t)
	raw = []byte(strings.ReplaceAll(string(raw), "__FIXTURE__", fx.Path))
	var d workflow.Definition
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d, fx
}

// Explicit and Ambiguous build fixture items.
func Explicit(id string) map[string]any {
	return map[string]any{"id": id, "kind": "review_requested", "body": "Please review."}
}

// Ambiguous builds a comment that needs interpretation.
func Ambiguous(id string) map[string]any {
	return map[string]any{"id": id, "kind": "comment", "body": "Not sure about this part?"}
}

func readExample(dir, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(RepoRoot(), "examples", dir, name))
}
