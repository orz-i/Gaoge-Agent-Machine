package v1

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"unicode/utf8"
)

// OperationWireRevision identifies the single durable operation envelope.
// Interactive terminals are a different protocol and retain their Command shape.
const OperationWireRevision = 2

// ErrInvalidOperationRequest marks a structurally valid but inadmissible operation.
var ErrInvalidOperationRequest = errors.New("invalid operation request")

type operationJSONCommand struct {
	Args []string `json:"args"`
	Dir  string   `json:"dir"`
}
type operationJSON struct {
	Commands        []operationJSONCommand `json:"commands"`
	TimeoutMS       int                    `json:"timeout_ms,omitempty"`
	Input           []byte                 `json:"input,omitempty"`
	ContinueOnError bool                   `json:"continue_on_error,omitempty"`
}

func (r OperationRequest) MarshalJSON() ([]byte, error) {
	wire := operationJSON{Commands: make([]operationJSONCommand, 0, len(r.Commands)), TimeoutMS: r.TimeoutMS, Input: r.Input, ContinueOnError: r.ContinueOnError}
	for _, c := range r.Commands {
		if c.Dir == "" {
			c.Dir = "."
		}
		wire.Commands = append(wire.Commands, operationJSONCommand(c))
	}
	return json.Marshal(wire)
}

// exactObject also rejects duplicates: map decoding would silently replace them.
func operationObject(raw []byte, keys ...string) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("expected operation object")
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok || !slices.Contains(keys, name) || fields[name] != nil {
			return nil, errors.New("unknown or duplicate operation field")
		}
		var v json.RawMessage
		if err = d.Decode(&v); err != nil {
			return nil, err
		}
		if bytes.Equal(v, []byte("null")) {
			return nil, errors.New("null operation field")
		}
		fields[name] = v
	}
	_, err = d.Token()
	return fields, err
}

func (r *OperationRequest) UnmarshalJSON(raw []byte) error {
	if !json.Valid(raw) || !utf8.Valid(raw) || !validDesktopEscapes(raw) {
		return errors.New("invalid operation JSON")
	}
	f, err := operationObject(raw, "commands", "timeout_ms", "input", "continue_on_error")
	if err != nil {
		return err
	}
	var out OperationRequest
	var cmds []json.RawMessage
	if err = json.Unmarshal(f["commands"], &cmds); err != nil {
		return err
	}
	if len(cmds) < 1 || len(cmds) > 16 {
		return errors.Join(ErrInvalidOperationRequest, errors.New("commands must contain 1..16 commands"))
	}
	for _, v := range cmds {
		c, e := decodeOperationCommand(v)
		if e != nil {
			return e
		}
		out.Commands = append(out.Commands, c)
	}
	if err = decodeOperationOptions(f, &out); err != nil {
		return err
	}
	if _, err = OperationCommands(out); err != nil {
		return errors.Join(ErrInvalidOperationRequest, err)
	}
	*r = out
	return nil
}

func decodeOperationCommand(v json.RawMessage) (Command, error) {
	cf, e := operationObject(v, "args", "dir")
	if e != nil {
		return Command{}, e
	}
	var args []*string
	if e = json.Unmarshal(cf["args"], &args); e != nil {
		return Command{}, e
	}
	c := Command{Dir: "."}
	for _, arg := range args {
		if arg == nil {
			return Command{}, errors.New("null argument")
		}
		c.Args = append(c.Args, *arg)
	}
	if dir := cf["dir"]; dir != nil {
		if e = json.Unmarshal(dir, &c.Dir); e != nil {
			return Command{}, e
		}
		if c.Dir == "" {
			c.Dir = "."
		}
	}
	return c, nil
}

func decodeOperationOptions(f map[string]json.RawMessage, out *OperationRequest) error {
	var err error
	if v := f["input"]; v != nil {
		var input string
		if err = json.Unmarshal(v, &input); err != nil {
			return err
		}
		if out.Input, err = base64.StdEncoding.DecodeString(input); err != nil {
			return err
		}
	}
	if v := f["timeout_ms"]; v != nil {
		if err = json.Unmarshal(v, &out.TimeoutMS); err != nil {
			return err
		}
	}
	if v := f["continue_on_error"]; v != nil {
		if err = json.Unmarshal(v, &out.ContinueOnError); err != nil {
			return err
		}
	}
	return nil
}
