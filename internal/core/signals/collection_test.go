package signals

import "testing"

func TestCollectionMethod(t *testing.T) {
	noBlock := storeTestSignal("s2")
	noBlock.Metadata = nil
	wrongType := storeTestSignal("s3")
	wrongType.Metadata = map[string]any{"collection": map[string]any{"method": 7}}
	disabled := storeTestSignal("s4")
	disabled.Enabled = false

	for _, tc := range []struct {
		name string
		sig  Signal
		want string
	}{
		{"method", storeTestSignal("s1"), MethodHTTPPull},
		{"no block", noBlock, ""},
		{"wrong type", wrongType, ""},
		{"not pollable", disabled, MethodHTTPPull},
	} {
		if got := CollectionMethod(tc.sig); got != tc.want {
			t.Errorf("%s: CollectionMethod = %q, want %q", tc.name, got, tc.want)
		}
	}
}
