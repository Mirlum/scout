package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// DecodeStrict decodes a JSON object into dst. It rejects:
//   - non-object top-level values,
//   - unknown struct fields (encoding/json's DisallowUnknownFields),
//   - duplicate object keys at any depth,
//   - trailing data after the JSON value.
//
// Every wire message must be decoded with this function on both sides. Unknown
// fields inside json.RawMessage members (sample payload, task args, result
// data) are rejected by their own validators, which also use the duplicate-key
// scan below.
func DecodeStrict(data []byte, dst any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return invalid(CodeBadRequest, "json", "must be a JSON object")
	}
	if err := checkNoDuplicateKeys(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return invalid(CodeBadRequest, "json", "%v", err)
	}
	if err := ensureEOF(dec); err != nil {
		return invalid(CodeBadRequest, "json", "%v", err)
	}
	return nil
}

// MarshalWire serializes v as compact JSON without HTML escaping and without
// a trailing newline. Use it for every wire message: json.Marshal escapes
// '<', '>' and '&' inside json.RawMessage fields, which would change the
// bytes of signed task args in transit. MarshalWire keeps raw members as
// compact JSON with their original escape sequences, matching what
// SignTask/Task.Verify hash.
func MarshalWire(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// checkNoDuplicateKeys walks the whole JSON document and rejects duplicate
// object keys at any depth.
func checkNoDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := scanJSONValue(dec); err != nil {
		return invalid(CodeBadRequest, "json", "%v", err)
	}
	tok, err := dec.Token()
	if err != io.EOF {
		if err == nil {
			_ = tok
			return invalid(CodeBadRequest, "json", "trailing data after JSON value")
		}
		return invalid(CodeBadRequest, "json", "%v", err)
	}
	return nil
}

func scanJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kt.(string)
			if !ok {
				return fmt.Errorf("object key is not a string")
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate object key %q", key)
			}
			seen[key] = struct{}{}
			if err := scanJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := end.(json.Delim); !ok || d != '}' {
			return fmt.Errorf("malformed JSON object")
		}
	case '[':
		for dec.More() {
			if err := scanJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := end.(json.Delim); !ok || d != ']' {
			return fmt.Errorf("malformed JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	return nil
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("trailing data after JSON value")
		}
		return err
	}
	return nil
}
