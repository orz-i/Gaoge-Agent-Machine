package v1

import _ "embed"

//go:embed schema.json
var schemaJSON []byte

// SchemaJSON returns a copy of the canonical GAM v1 JSON Schema document.
func SchemaJSON() []byte {
	out := make([]byte, len(schemaJSON))
	copy(out, schemaJSON)
	return out
}
