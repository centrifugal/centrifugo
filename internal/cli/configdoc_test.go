package cli

import (
	"regexp"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"
)

// Option keys are snake_case; an unexported Go field would show up as its
// camelCase name (for example namespaceOptions), documented as an option
// with an environment variable that does nothing.
var optionKeyRe = regexp.MustCompile(`^[a-z0-9_\[\]]+$`)

func checkKeys(t *testing.T, docs []FieldDoc) {
	t.Helper()
	for _, d := range docs {
		if !optionKeyRe.MatchString(d.Name) {
			t.Errorf("configdoc documents %q (field %q, Go name %s), which is not an option key", d.Name, d.Field, d.GoName)
		}
		checkKeys(t, d.Children)
	}
}

func TestDocumentStructSkipsUnexportedFields(t *testing.T) {
	docs := documentStruct(config.Config{}, "", 1)
	if len(docs) == 0 {
		t.Fatal("no docs generated")
	}
	checkKeys(t, docs)
}

func TestDocumentStructSkipsUnexportedFieldsOfAnyStruct(t *testing.T) {
	type sample struct {
		Visible string `json:"visible" doc:"shown"`
		hidden  map[string]string
	}
	docs := documentStruct(sample{Visible: "v", hidden: map[string]string{}}, "", 1)
	if len(docs) != 1 || docs[0].Name != "visible" {
		t.Fatalf("want only the exported field, got %+v", docs)
	}
}
