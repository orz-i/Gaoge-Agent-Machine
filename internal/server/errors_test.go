package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// An ID that matches the pattern but is invalid for the store (a Windows
// device name) is a client error, not a failed operation.
func TestRespondErrorInvalidOperationID(t *testing.T) {
	w := httptest.NewRecorder()
	respondError(w, machine.ErrInvalidOperationID, nil)
	var body v1.Error
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || body.Code != "invalid_id" || body.Receipt != nil {
		t.Fatalf("got %d %+v", w.Code, body)
	}
}
