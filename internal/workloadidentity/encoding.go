// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workloadidentity

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"unicode/utf8"
)

const maxContractBytes = 64 * 1024

func DecodeProfile(data []byte) (Profile, error) {
	var p Profile
	if strictDecode(data, &p) != nil || p.Validate() != nil {
		return Profile{}, ErrInvalidContract
	}
	return p, nil
}

func DecodeBinding(data []byte) (Binding, error) {
	var b Binding
	if strictDecode(data, &b) != nil || b.Validate() != nil {
		return Binding{}, ErrInvalidContract
	}
	return b, nil
}

// encoding/json alone accepts duplicate keys, case-insensitive field aliases
// and missing zero-valued fields. Validate exact keys and complete structure
// before unmarshalling; all contract fields are required, including empty peer
// arrays and the zero container index. Reject null instead of interpreting it
// as an absent/zero value. Errors never echo contract/evidence input.
func strictDecode(data []byte, target any) error {
	if len(data) == 0 || len(data) > maxContractBytes || !utf8.Valid(data) {
		return ErrInvalidContract
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if checkJSONValue(decoder, reflect.TypeOf(target).Elem()) != nil {
		return ErrInvalidContract
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ErrInvalidContract
	}
	if err := json.Unmarshal(data, target); err != nil {
		return ErrInvalidContract
	}
	return nil
}

func checkJSONValue(decoder *json.Decoder, typ reflect.Type) error {
	token, err := decoder.Token()
	if err != nil || token == nil {
		return ErrInvalidContract
	}
	switch typ.Kind() {
	case reflect.Struct:
		if token != json.Delim('{') {
			return ErrInvalidContract
		}
		fields := make(map[string]reflect.Type, typ.NumField())
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			fields[field.Tag.Get("json")] = field.Type
		}
		seen := make(map[string]bool, len(fields))
		for decoder.More() {
			keyToken, err := decoder.Token()
			key, ok := keyToken.(string)
			fieldType, known := fields[key]
			if err != nil || !ok || !known || seen[key] {
				return ErrInvalidContract
			}
			seen[key] = true
			if err := checkJSONValue(decoder, fieldType); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') || len(seen) != len(fields) {
			return ErrInvalidContract
		}
	case reflect.Slice:
		if token != json.Delim('[') {
			return ErrInvalidContract
		}
		count := 0
		for decoder.More() {
			count++
			if count > 64 || checkJSONValue(decoder, typ.Elem()) != nil {
				return ErrInvalidContract
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return ErrInvalidContract
		}
	case reflect.String:
		if _, ok := token.(string); !ok {
			return ErrInvalidContract
		}
	case reflect.Int64, reflect.Uint32, reflect.Uint64:
		if _, ok := token.(json.Number); !ok {
			return ErrInvalidContract
		}
	default:
		return ErrInvalidContract
	}
	return nil
}
