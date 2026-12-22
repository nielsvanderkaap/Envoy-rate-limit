package store

import (
	"reflect"
	"testing"

	"example.com/llm-access/internal/limits"
)

func TestPickLimits(t *testing.T) {
	rows := []limitRow{
		{"gpt-4o", ScopeBucket, "requests", 5},
		{"gpt-4o", ScopeBucket, "tokens", 1000},
		{"*", ScopeBucket, "tokens", 99},
		{"*", ScopeClient, "tokens", 5000},
		{"gpt-4o", ScopeBucket, "unknown", 1}, // ignored
	}

	// Each scope picks the model's own rows, or else '*'.
	m, ls := pickLimits(rows, "gpt-4o", ScopeBucket)
	want := []limits.Limit{{Kind: limits.Requests, Amount: 5}, {Kind: limits.Tokens, Amount: 1000}}
	if m != "gpt-4o" || !reflect.DeepEqual(ls, want) {
		t.Fatalf("bucket: %q %v", m, ls)
	}
	m, ls = pickLimits(rows, "gpt-4o", ScopeClient)
	if m != "*" || !reflect.DeepEqual(ls, []limits.Limit{{Kind: limits.Tokens, Amount: 5000}}) {
		t.Fatalf("client: %q %v", m, ls)
	}
	m, ls = pickLimits(rows, "gpt-4.1", ScopeBucket)
	if m != "*" || !reflect.DeepEqual(ls, []limits.Limit{{Kind: limits.Tokens, Amount: 99}}) {
		t.Fatalf("fallback: %q %v", m, ls)
	}
	if m, ls = pickLimits(nil, "gpt-4o", ScopeBucket); m != "" || ls != nil {
		t.Fatalf("none: %q %v", m, ls)
	}
}

func TestClientAllowed(t *testing.T) {
	for _, tc := range []struct {
		a    ModelAccess
		want bool
	}{
		{ModelAccess{}, false},
		{ModelAccess{BucketModel: "*"}, true},
		{ModelAccess{ClientModel: "gpt-4o"}, true},
	} {
		if got := tc.a.ClientAllowed(); got != tc.want {
			t.Errorf("%+v: %v", tc.a, got)
		}
	}
}
