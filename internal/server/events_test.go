package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestTerminalReceiptWaitsForFinalOutput(t *testing.T) {
	req := httptest.NewRequest("GET", "/events", nil)
	w := httptest.NewRecorder()
	reads := 0
	streamEvents(w, req, []int64{0, 0}, []machine.OutputChunk{{}, {}},
		func() (machine.OperationReceipt, error) {
			return machine.OperationReceipt{ID: "op", State: machine.OperationSucceeded}, nil
		},
		func(stream string, offset int64) (machine.OutputChunk, error) {
			reads++
			if stream == "stdout" {
				return machine.OutputChunk{Data: []byte("final"), NextOffset: 5, Complete: true}, nil
			}
			return machine.OutputChunk{Complete: true}, nil
		})
	body := w.Body.String()
	if reads != 2 || strings.Count(body, "event: receipt") != 1 || !strings.Contains(body, "ZmluYWw=") || strings.Index(body, "event: output") > strings.Index(body, "event: receipt") {
		t.Fatalf("terminal receipt preceded final output: reads=%d body=%s", reads, body)
	}
}
