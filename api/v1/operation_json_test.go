package v1_test

import (
	"encoding/json"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestOperationRevisionTwo(t *testing.T) {
	var req v1.OperationRequest
	for _, bad := range []string{
		`{"command":{"args":["echo"]}}`, `{"commands":[{"args":["echo"]}],"command":{}}`, `{"Commands":[{"args":["echo"]}]}`, `{"commands":[{"Args":["echo"]}]}`, `{"commands":[{"args":["echo"],"Dir":"."}]}`,
		`{"commands":[{"args":["echo"],"args":["pwd"]}]}`, `{"commands":[]}`, `{"commands":[{"args":[]}]}`, `{"commands":[{"args":[""]}]}`, `{"commands":[{"args":["pwd",null]}]}`, `{"commands":[{"args":["pwd"],"dir":null}]}`, `{"commands":[` + strings.Repeat(`{"args":["pwd"]},`, 16) + `{"args":["pwd"]}]}`,
	} {
		if err := json.Unmarshal([]byte(bad), &req); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	var want string
	for _, dir := range []string{"", `,"dir":""`, `,"dir":"."`} {
		if err := json.Unmarshal([]byte(`{"commands":[{"args":["pwd"]`+dir+`}]}`), &req); err != nil {
			t.Fatal(err)
		}
		if len(req.Commands) != 1 || req.Commands[0].Dir != "." {
			t.Fatal(req)
		}
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if want != "" && string(b) != want {
			t.Fatal(string(b), want)
		}
		want = string(b)
	}
}
