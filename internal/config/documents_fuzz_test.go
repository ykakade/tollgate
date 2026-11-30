package config

import (
	"errors"
	"testing"
)

// FuzzTrailingDocument checks that a valid configuration followed by a
// second YAML document is never accepted, whatever that document holds:
// Tollgate reads only one document, so the settings of a second one would
// be lost without a word. M1 validation found the bug that additional
// YAML documents were accepted (docs/m1-validation.md).
func FuzzTrailingDocument(f *testing.F) {
	// The cases of TestParseRejectsTrailingDocuments.
	f.Add("version: 2\n")
	f.Add("")
	f.Add("version: [\n")
	f.Add("# only a comment\n")
	f.Add("...\n")
	f.Add("tenants: []\n...\n---\n")
	f.Add("!!null\n")
	f.Fuzz(func(t *testing.T, doc string) {
		cfg, err := Parse("t.yaml", []byte(validConfig+"---\n"+doc), testEnv())
		if err == nil || cfg != nil {
			t.Fatalf("Parse accepted a second document %q", doc)
		}
		if _, ok := errors.AsType[*ValidationError](err); !ok {
			t.Fatalf("err is %T, want *ValidationError", err)
		}
	})
}
