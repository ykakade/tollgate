package redact

import (
	"bytes"
	"encoding/json/v2"
	"testing"
)

func TestRedactionRoundTripAndPrefixInvariant(t *testing.T) {
	r, err := New([]string{KindEmail}, nil)
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{"plain", "test@example.com", "two@example.org", "quote: \"test@example.com\""}
	mask := func(text []string) ([]byte, *Mapping) {
		t.Helper()
		wire, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		masked, mapping, err := r.Mask(wire)
		if err != nil {
			t.Fatal(err)
		}
		if restored := mapping.UnmaskJSON(masked); !bytes.Equal(restored, wire) {
			t.Fatalf("round trip of %q returned %s", text, restored)
		}
		for _, secret := range []string{texts[1], texts[2]} {
			if bytes.Contains(masked, []byte(secret)) {
				t.Fatalf("masked prompt still contains %q: %s", secret, masked)
			}
		}
		return masked, mapping
	}
	for _, first := range texts {
		for _, second := range texts {
			prefix, _ := mask([]string{first, second})
			for _, added := range texts {
				next, _ := mask([]string{first, second, added})
				if !bytes.HasPrefix(next, prefix[:len(prefix)-1]) {
					t.Fatalf("masking a suffix changed the prefix: %s -> %s", prefix, next)
				}
			}
		}
	}
	_, left := mask([]string{texts[1]})
	_, right := mask([]string{texts[2]})
	if left.Restore("[EMAIL_1]") != texts[1] || right.Restore("[EMAIL_1]") != texts[2] {
		t.Fatal("two requests did not keep their own mapping for [EMAIL_1]")
	}
}
