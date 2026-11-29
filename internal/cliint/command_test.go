package cliint

import (
	"reflect"
	"testing"
)

func TestGHReadCommandArguments(t *testing.T) {
	for _, tc := range []struct{ input, want []any }{
		{[]any{"api", "search/issues?q=is%3Apr&page=2"}, []any{"api", "--method=GET", "search/issues?q=is%3Apr&page=2"}},
		{[]any{"search", "prs", "--created=2026-11-29", "--json=title,createdAt"}, []any{"search", "prs", "--created=2026-11-29", "--json=title,createdAt"}},
		{[]any{"api", "repos/org/repo/issues", "--method=POST"}, nil},
		{[]any{"api", "/%67raphql"}, nil},
		{[]any{"api", "%2f%2fother.example/path"}, nil},
		{[]any{"api", "repos/%2e%2e/user"}, nil},
		{[]any{"search", "prs", "--web=true", "--json=title"}, nil},
		{[]any{"search", "prs", "--json=title", "--template=bad"}, nil},
		{[]any{"pr", "merge"}, nil},
	} {
		got, err := ghReadArgs(map[string]any{"args": tc.input})
		if tc.want == nil {
			if err == nil {
				t.Errorf("%v was accepted as %v", tc.input, got)
			}
			continue
		}
		want := make([]string, len(tc.want))
		for i, arg := range tc.want {
			want[i] = arg.(string)
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%v produced %v, %v; want %v", tc.input, got, err, want)
		}
	}
}
