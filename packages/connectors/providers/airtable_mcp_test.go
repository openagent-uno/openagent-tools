package providers

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAirtableMCPRejectsUndeclaredOrInvalidMetadata(t *testing.T) {
	const valid = `{"tables":[{"id":"tbl123456789ABCDE","name":"Tasks","primaryFieldId":"fld123456789ABCDE","fields":[{"id":"fld123456789ABCDE","name":"Title","type":"singleLineText"}]}]}`
	for _, fixture := range []struct{ name, raw string }{
		{"undeclared base field", strings.Replace(valid, `{"tables":`, `{"baseId":"app123456789ABCDE","tables":`, 1)},
		{"undeclared table field", strings.Replace(valid, `"name":"Tasks"`, `"name":"Tasks","records":[]`, 1)},
		{"invalid table identifier", strings.Replace(valid, `"tbl123456789ABCDE"`, `"app123456789ABCDE"`, 1)},
		{"invalid description", strings.Replace(valid, `"name":"Title"`, `"name":"Title","description":null`, 1)},
		{"invalid field type", strings.Replace(valid, `"singleLineText"`, `42`, 1)},
		{"duplicate field identifier", strings.Replace(valid, `"fields":[`,
			`"fields":[{"id":"fld123456789ABCDE","name":"Duplicate","type":"singleLineText"},`, 1)},
		{"invalid title", strings.Replace(valid, `"Tasks"`, `"Tasks\u0000"`, 1)},
		{"table limit", `{"tables":[` + strings.Repeat("null,", airtableMCPMaxTables) + `null]}`},
		{"field limit", strings.Replace(valid, `"fields":[`, `"fields":[`+strings.Repeat("null,", airtableMCPMaxFields), 1)},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			raw, err := decodeUniqueMCPJSON([]byte(fixture.raw), workspaceMCPMaxResponse)
			if err != nil {
				t.Fatal("invalid synthetic result")
			}
			if data, err := projectAirtableMCPTables(raw); err == nil || data != nil {
				t.Fatal("undeclared or invalid Airtable metadata reached the caller")
			}
		})
	}
	raw, err := decodeUniqueMCPJSON([]byte(`{"tables":[]}`), workspaceMCPMaxResponse)
	if err != nil {
		t.Fatal(err)
	}
	result, err := projectAirtableMCPTables(raw)
	wire, marshalErr := json.Marshal(result)
	if err != nil || marshalErr != nil || string(wire) != `{"tables":[]}` {
		t.Fatal("empty Airtable result lost its array contract")
	}
}
