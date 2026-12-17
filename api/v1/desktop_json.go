package v1

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// DesktopContentDigest returns the RFC 9530 field value for the original bytes.
func DesktopContentDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
}

// VerifyDesktopContentDigest takes Header.Values, not Header.Get. Accept exactly
// one canonical SHA-256 field and never re-encode the received body to check it.
func VerifyDesktopContentDigest(body []byte, values []string) error {
	if len(body) == 0 || len(values) != 1 || values[0] != DesktopContentDigest(body) {
		return errors.New("missing or invalid desktop Content-Digest")
	}
	return nil
}

// DecodeDesktopJSON reads one negotiated message into a fresh value. It is also
// the strict entry point for response types shared with the legacy protocol.
// Use the corresponding ValidateBound/ValidateResult for request-dependent facts.
func DecodeDesktopJSON(body []byte, dst any) error {
	ptr := reflect.ValueOf(dst)
	if ptr.Kind() != reflect.Pointer || ptr.IsNil() || ptr.Elem().Kind() != reflect.Struct {
		return errors.New("desktop JSON requires a struct pointer")
	}
	if !json.Valid(body) || !utf8.Valid(body) || !validDesktopEscapes(body) {
		return errors.New("invalid desktop JSON or Unicode")
	}
	value := reflect.New(ptr.Elem().Type()).Elem()
	if err := readDesktopValue(json.NewDecoder(bytes.NewReader(body)), value); err != nil {
		return err
	}
	if err := validateDesktopWire(value.Interface()); err != nil {
		return err
	}
	ptr.Elem().Set(value)
	return nil
}

// EncodeDesktopJSON validates before encoding, in particular before a nil slice
// could become null or invalid input text could become a replacement character.
func EncodeDesktopJSON(message any) ([]byte, error) {
	v := reflect.Indirect(reflect.ValueOf(message))
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return nil, errors.New("desktop JSON requires a message")
	}
	if err := validateDesktopWire(v.Interface()); err != nil {
		return nil, err
	}
	return json.Marshal(message)
}

func validateDesktopWire(message any) error {
	switch v := message.(type) {
	case interface{ Validate() error }:
		return v.Validate()
	case DesktopSession:
		return v.validateCreated()
	case DesktopSnapshot:
		if v.Displays == nil || v.Windows == nil {
			return errors.New("desktop snapshot requires displays and windows lists")
		}
		return validateDesktopDisplays(v.Displays)
	case MobileSession:
		return v.validateCreated()
	case MobileSnapshot:
		return validateMobileWire(v)
	case MobileActionResult:
		return validateMobileWire(v)
	case DesktopControlResult:
		return v.validateTransfer()
	case DesktopActionResult:
		if !validDelivery(v) {
			return errors.New("invalid desktop delivery or retry")
		}
	case Error:
		return validateDesktopError(v)
	}
	return nil
}

func (s DesktopSession) validateCreated() error {
	if s.Bound == nil || !s.Bound.supported() || s.DesktopLocked {
		return errors.New("negotiated desktop binding required")
	}
	if _, err := s.expiry(); err != nil {
		return err
	}
	if err := s.validateDisplay(); err != nil {
		return err
	}
	return s.validateInitialControl()
}

func validateDesktopError(v Error) error {
	if v.Retry != nil && *v.Retry || (v.Code == CodeOutcomeUnknown || v.Delivery != "") && v.Retry == nil {
		return errors.New("desktop outcome requires retry:false")
	}
	if v.Delivery != "" && (v.Delivery != DesktopDeliveryNotDelivered || v.Code == CodeOutcomeUnknown) {
		return errors.New("invalid desktop error delivery")
	}
	return nil
}

// encoding/json accepts lone UTF-16 surrogates and silently replaces them. The
// input has already passed json.Valid, so every escape has all its hex digits.
func validDesktopEscapes(body []byte) bool {
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			continue
		}
		i++
		if body[i] != 'u' {
			continue
		}
		r := desktopEscapeRune(body[i+1 : i+5])
		i += 4
		if !utf16.IsSurrogate(r) {
			continue
		}
		if i+6 >= len(body) || body[i+1] != '\\' || body[i+2] != 'u' || utf16.DecodeRune(r, desktopEscapeRune(body[i+3:i+7])) == utf8.RuneError {
			return false
		}
		i += 6
	}
	return true
}

func desktopEscapeRune(hex []byte) rune {
	n, err := strconv.ParseUint(string(hex), 16, 16)
	if err != nil {
		return utf8.RuneError
	}
	return rune(n)
}

// Descend only through the declared struct/slice shape. The standard decoder
// still checks primitive types and overflow. Decoding through a pointer also
// catches null for primitives where json.Unmarshal would silently do nothing.
func readDesktopValue(dec *json.Decoder, v reflect.Value) error {
	if v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		return readDesktopObject(dec, v)
	case reflect.Slice:
		return readDesktopArray(dec, v)
	}
	scalar := reflect.New(reflect.PointerTo(v.Type()))
	if err := dec.Decode(scalar.Interface()); err != nil {
		return err
	}
	if scalar.Elem().IsNil() {
		return errors.New("null desktop field")
	}
	v.Set(scalar.Elem().Elem())
	return nil
}

func readDesktopArray(dec *json.Decoder, v reflect.Value) error {
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return errors.New("expected desktop array")
	}
	v.Set(reflect.MakeSlice(v.Type(), 0, 0))
	for dec.More() {
		item := reflect.New(v.Type().Elem()).Elem()
		if err := readDesktopValue(dec, item); err != nil {
			return err
		}
		v.Set(reflect.Append(v, item))
	}
	_, err := dec.Token()
	return err
}

type desktopJSONField struct {
	value    reflect.Value
	optional bool
}

func desktopFields(v reflect.Value, fields map[string]desktopJSONField) {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		name, option, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			desktopFields(v.Field(i), fields)
		} else if f.IsExported() && name != "" && name != "-" {
			fields[name] = desktopJSONField{v.Field(i), option == "omitempty"}
		}
	}
}

func readDesktopObject(dec *json.Decoder, v reflect.Value) error {
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected desktop object")
	}
	remaining := make(map[string]desktopJSONField, v.NumField())
	desktopFields(v, remaining)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		field, found := remaining[name]
		if !ok || !found {
			return errors.New("unknown or duplicate desktop field")
		}
		delete(remaining, name)
		if err := readDesktopValue(dec, field.value); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if field.optional && field.value.IsZero() && strictDesktopArguments(v) {
			return fmt.Errorf("unexpected empty desktop field %s", name)
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	return checkDesktopFields(v, remaining)
}

func strictDesktopArguments(v reflect.Value) bool {
	switch v.Interface().(type) {
	case DesktopStrictCreate, DesktopProfile, DesktopActionSpec, DesktopStrictAction, DesktopStrictControl:
		return true
	case MobileStrictCreate, MobileProfile, MobileActionSpec, MobileStrictAction:
		return true
	}
	return false
}

func checkDesktopFields(v reflect.Value, remaining map[string]desktopJSONField) error {
	for name, f := range remaining {
		if !f.optional {
			return fmt.Errorf("missing desktop field %s", name)
		}
	}
	if s, ok := v.Interface().(DesktopSession); ok && s.Bound != nil && s.Bound.InputPolicy == DesktopPolicyReadOnly {
		for _, name := range []string{"controlOwner", "controlEpoch", "observationNeeded"} {
			if _, absent := remaining[name]; !absent {
				return errors.New("unexpected control fields on read_only desktop")
			}
		}
	}
	if s, ok := v.Interface().(MobileSession); ok && s.Bound != nil && s.Bound.InputPolicy == MobilePolicyReadOnly {
		for _, name := range []string{"controlOwner", "controlEpoch", "observationNeeded"} {
			if _, absent := remaining[name]; !absent {
				return errors.New("unexpected control fields on read_only mobile")
			}
		}
	}
	return nil
}

// New request types use strict decoding even through an ordinary json.Decoder.
func (r *DesktopStrictCreate) UnmarshalJSON(data []byte) error { return DecodeDesktopJSON(data, r) }

func (a *DesktopStrictAction) UnmarshalJSON(data []byte) error { return DecodeDesktopJSON(data, a) }

func (c *DesktopStrictControl) UnmarshalJSON(data []byte) error { return DecodeDesktopJSON(data, c) }

func (d *DesktopDiscovery) UnmarshalJSON(data []byte) error { return DecodeDesktopJSON(data, d) }

func (p *DesktopProfile) UnmarshalJSON(data []byte) error { return DecodeDesktopJSON(data, p) }

func (s *DesktopActionSpec) UnmarshalJSON(data []byte) error { return DecodeDesktopJSON(data, s) }
