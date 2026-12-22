package report_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/report"
)

// properties collects every property name defined anywhere in the schema.
func properties(node any, names map[string]bool) {
	switch n := node.(type) {
	case map[string]any:
		if props, ok := n["properties"].(map[string]any); ok {
			for name := range props {
				names[name] = true
			}
		}
		for _, v := range n {
			properties(v, names)
		}
	case []any:
		for _, v := range n {
			properties(v, names)
		}
	}
}

// fields collects the JSON names of a type and every type it holds.
func fields(t reflect.Type, names map[string]bool, seen map[reflect.Type]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		names[name] = true
		fields(f.Type, names, seen)
	}
}

func TestTheSchemaDescribesEveryFieldOfTheDocument(t *testing.T) {
	data, err := os.ReadFile("../../docs/info.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	inSchema := map[string]bool{}
	properties(schema, inSchema)
	inCode := map[string]bool{}
	fields(reflect.TypeFor[report.Document](), inCode, map[reflect.Type]bool{})
	var missing, extra []string
	for name := range inCode {
		if !inSchema[name] {
			missing = append(missing, name)
		}
	}
	for name := range inSchema {
		if !inCode[name] {
			extra = append(extra, name)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("not in the schema: %v; not in the code: %v", missing, extra)
	}
}
