// Package jsonsafe rejects ambiguous JSON before decoding into API data types.
package jsonsafe

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
)

// Unmarshal rejects duplicate decoded keys at every depth. Struct fields also
// reject case aliases that encoding/json would otherwise silently overwrite.
// Map keys (for example JSON Schema properties) remain case-sensitive.
func Unmarshal(raw []byte, target any) error {
	if err := Validate(raw, reflect.TypeOf(target)); err != nil {
		return err
	}
	return json.Unmarshal(raw, target)
}
func DecodeStrict(raw []byte, target any) error {
	if err := Validate(raw, reflect.TypeOf(target)); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return err
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		return errors.New("invalid trailing JSON")
	}
	return nil
}
func Validate(raw []byte, target reflect.Type) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := walk(d, target, 0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("invalid JSON document")
	}
	return nil
}
func indirect(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}
func field(t reflect.Type, key string) (string, reflect.Type) {
	t = indirect(t)
	if t == nil {
		return key, nil
	}
	if t.Kind() == reflect.Map {
		return key, t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return key, nil
	}
	// Prefer exact tags, matching encoding/json; embedded options are flattened.
	for _, fold := range []bool{false, true} {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			tag := strings.Split(f.Tag.Get("json"), ",")[0]
			if tag == "-" {
				continue
			}
			if f.Anonymous && tag == "" {
				n, ft := field(f.Type, key)
				if ft != nil {
					return n, ft
				}
				continue
			}
			if tag == "" {
				tag = f.Name
			}
			if tag == key || fold && strings.EqualFold(tag, key) {
				return tag, f.Type
			}
		}
	}
	return key, nil
}
func walk(d *json.Decoder, t reflect.Type, depth int) error {
	if depth > 128 {
		return errors.New("JSON nesting too deep")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	t = indirect(t)
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			tok, err := d.Token()
			if err != nil {
				return err
			}
			key, ok := tok.(string)
			if !ok {
				return errors.New("invalid object key")
			}
			canonical, ft := field(t, key)
			if seen[canonical] {
				return errors.New("ambiguous duplicate JSON field")
			}
			seen[canonical] = true
			if err = walk(d, ft, depth+1); err != nil {
				return err
			}
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("invalid JSON object")
		}
	case '[':
		var element reflect.Type
		if t != nil && (t.Kind() == reflect.Array || t.Kind() == reflect.Slice) {
			element = t.Elem()
		}
		for d.More() {
			if err = walk(d, element, depth+1); err != nil {
				return err
			}
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid JSON array")
		}
	default:
		return errors.New("invalid JSON delimiter")
	}
	return nil
}
