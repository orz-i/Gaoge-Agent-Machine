package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

func TestWorkflowRegressionCommandAndResourceInputBounds(t *testing.T) {
	for _, raw := range []string{
		`program arg`, `[]`, `null`, `[null]`, `["program", null]`, `["program",1]`, `[""]`, `["program","\u0000"]`,
		`["` + strings.Repeat("a", MaxArgvBytes) + `"]`,
	} {
		if _, err := ParseTaskCommand(raw, "."); err == nil {
			t.Errorf("invalid argv accepted: %.80q", raw)
		}
	}
	for _, cwd := range []string{"../escape", "/tmp", `C:\temp`, `dir\..\escape`, "bad\x00dir"} {
		if _, err := ParseTaskCommand(`["program"]`, cwd); err == nil {
			t.Errorf("unsafe working directory accepted: %q", cwd)
		}
	}
	if _, err := ParseTaskCommand(`["program","","literal ; && $HOME"]`, "docs/./子目录"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`null`, `[]`, `{}`, `{"memory":-1}`, `{"image":"override"}`, `{"workspace":"override"}`, `{"unknown":1}`, `{"memory":1}`, `{"pids_limit":-2}`, `{"network_mode":"host"}`, `{"nano_cpus":1}`, `{} {}`,
	} {
		_, err := ParseMachineConfig("allowed:latest", "gam-workspace-existing", raw)
		if raw == "{}" {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil {
			t.Errorf("invalid config accepted: %s", raw)
		}
	}
	config, err := ParseMachineConfig("allowed:latest", "gam-workspace-existing", `{"memory":268435456,"nano_cpus":500000000,"network_mode":"none","pids_limit":64}`)
	if err != nil || config.Memory != 268435456 || config.NanoCPUs != 500000000 || config.PidsLimit != 64 {
		t.Fatalf("resource config = %+v / %v", config, err)
	}
}

func TestWorkflowRegressionFailuresNeverExposeServerProse(t *testing.T) {
	secret := "Bearer fixture-token reflected /private/workspace-password"
	for _, status := range []int{400, 401, 403, 404, 409, 413, 500, 503} {
		for _, err := range []error{
			&client.APIError{Status: status, Detail: v1.Error{Code: secret, Message: secret}},
			errors.New(secret),
		} {
			for _, result := range []ActionState{requestFailure(err), mutationFailure(err)} {
				text := fmt.Sprintf("%+v", result)
				if strings.Contains(text, secret) || strings.Contains(text, "fixture-token") || strings.Contains(text, "workspace-password") || result.Error == "" {
					t.Fatalf("unsafe failure = %s", text)
				}
			}
		}
	}
	task := Task{ID: "task", MachineID: "local"}
	if !applyReceipt(&task, v1.OperationReceipt{ID: "task", MachineID: "local", State: v1.OperationFailed, Error: secret}) || strings.Contains(task.Receipt.Error, secret) {
		t.Fatalf("receipt exposed server error: %+v", task)
	}
	if got := requestFailure(&client.APIError{Status: http.StatusConflict, Detail: v1.Error{Message: secret}}); got.Details != "HTTP 409" {
		t.Fatalf("safe status lost: %+v", got)
	}
}

func TestWorkflowRegressionPathsStayLiteralAndConfined(t *testing.T) {
	for _, name := range []string{"docs/文 #?%.txt", "with space/leaf", "file%2Fname", "<literal>&"} {
		got, err := RemotePath(name)
		if err != nil || got != name {
			t.Errorf("path %q became %q / %v", name, got, err)
		}
	}
	for _, entry := range []string{"../escape", "..", ".", "", "nested/escape", `nested\escape`} {
		if _, err := JoinRemotePath("docs", entry); err == nil {
			t.Errorf("unsafe server entry accepted: %q", entry)
		}
	}
	for _, name := range []string{"../../escape", "docs/../escape", "/absolute", `\\server\share`, "a\nfile", "dir/C:stream", strings.Repeat("a", MaxPathBytes+1)} {
		if _, err := RemotePath(name); err == nil {
			t.Errorf("unsafe path accepted: %.80q", name)
		}
	}
}
