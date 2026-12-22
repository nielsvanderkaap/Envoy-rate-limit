package store

import (
	"reflect"
	"strings"
	"testing"
)

func TestPickBudgets(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	rows := []ModelLimits{
		{Model: "gpt-4o", BucketTokens: n(1000)},
		{Model: "*", BucketTokens: n(99), ClientTokens: n(5000)},
	}

	// Each kind comes from the model's own row, or else from '*'.
	bucket, client := pickBudgets(rows, "gpt-4o")
	if !reflect.DeepEqual(bucket, &Budget{"gpt-4o", 1000}) || !reflect.DeepEqual(client, &Budget{"*", 5000}) {
		t.Fatalf("gpt-4o: %v %v", bucket, client)
	}
	bucket, client = pickBudgets(rows, "gpt-4.1")
	if !reflect.DeepEqual(bucket, &Budget{"*", 99}) || !reflect.DeepEqual(client, &Budget{"*", 5000}) {
		t.Fatalf("fallback: %v %v", bucket, client)
	}
	if bucket, client = pickBudgets(nil, "gpt-4o"); bucket != nil || client != nil {
		t.Fatalf("none: %v %v", bucket, client)
	}
}

func TestClientAllowed(t *testing.T) {
	for _, tc := range []struct {
		a    ModelAccess
		want bool
	}{
		{ModelAccess{}, false},
		{ModelAccess{Bucket: &Budget{"*", 1}}, true},
		{ModelAccess{Client: &Budget{"gpt-4o", 1}}, true},
	} {
		if got := tc.a.ClientAllowed(); got != tc.want {
			t.Errorf("%+v: %v", tc.a, got)
		}
	}
}

func TestBucketID(t *testing.T) {
	alice := BucketID("chat-app", "alice")
	if len(alice) != 32 || strings.Trim(alice, "0123456789abcdef") != "" {
		t.Fatalf("not 32 hex characters: %q", alice)
	}
	if BucketID("chat-app", "alice") != alice {
		t.Fatal("not stable")
	}
	// A user, another client application's user and a client application's own keys
	// all differ, also where joining the parts naively would collide.
	ids := map[string]bool{}
	for _, in := range [][2]string{
		{"chat-app", "alice"}, {"batch-app", "alice"}, {"chat-app", "bob"},
		{"chat-app", ""}, {"batch-app", ""}, {"a:b", "c"}, {"a", "b:c"}, {"a:1:b", ""}, {"a", "1:b"},
	} {
		id := BucketID(in[0], in[1])
		if ids[id] {
			t.Fatalf("duplicate bucket id for %q", in)
		}
		ids[id] = true
	}
}
