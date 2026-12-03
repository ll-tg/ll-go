package schema

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const URL = "https://raw.githubusercontent.com/ll-tg/api/main/api.min.json"
const maxSchemaBytes = 16 << 20

type Document struct {
	Version string   `json:"version"`
	Methods []Method `json:"methods"`
	Types   []Type   `json:"types"`
}
type Method struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Parameters  []Parameter `json:"parameters"`
}
type Parameter struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}
type Type struct {
	Name   string      `json:"name"`
	Fields []Parameter `json:"fields"`
}

// UnmarshalJSON accepts the upstream minimized schema, whose methods/types are
// maps and whose parameter types are arrays, as well as compact fixture documents.
func (d *Document) UnmarshalJSON(data []byte) error {
	var raw struct {
		Version string          `json:"version"`
		Methods json.RawMessage `json:"methods"`
		Types   json.RawMessage `json:"types"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	d.Version = raw.Version
	if len(raw.Methods) == 0 {
		return fmt.Errorf("missing methods")
	}
	var list []Method
	if err := json.Unmarshal(raw.Methods, &list); err == nil {
		d.Methods = list
	} else {
		var table map[string]json.RawMessage
		if e := json.Unmarshal(raw.Methods, &table); e != nil {
			return fmt.Errorf("methods must be an object or array: %w", e)
		}
		keys := make([]string, 0, len(table))
		for key := range table {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			b := table[key]
			m, e := decodeMethod(key, b)
			if e != nil {
				return e
			}
			d.Methods = append(d.Methods, m)
		}
	}
	if len(raw.Types) > 0 {
		var table map[string]json.RawMessage
		if json.Unmarshal(raw.Types, &table) == nil {
			keys := make([]string, 0, len(table))
			for key := range table {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				b := table[key]
				var x struct {
					Name   string            `json:"name"`
					Fields []json.RawMessage `json:"fields"`
				}
				if e := json.Unmarshal(b, &x); e != nil {
					return e
				}
				t := Type{Name: x.Name}
				if t.Name == "" {
					t.Name = key
				}
				for _, f := range x.Fields {
					p, e := decodeParameter(f)
					if e != nil {
						return e
					}
					t.Fields = append(t.Fields, p)
				}
				d.Types = append(d.Types, t)
			}
		} else {
			_ = json.Unmarshal(raw.Types, &d.Types)
		}
	}
	return nil
}
func decodeMethod(key string, b []byte) (Method, error) {
	var x struct {
		Name        string            `json:"name"`
		Description json.RawMessage   `json:"description"`
		Fields      []json.RawMessage `json:"fields"`
		Parameters  []json.RawMessage `json:"parameters"`
	}
	if e := json.Unmarshal(b, &x); e != nil {
		return Method{}, e
	}
	m := Method{Name: x.Name}
	if m.Name == "" {
		m.Name = key
	}
	_ = json.Unmarshal(x.Description, &m.Description)
	fields := x.Fields
	if fields == nil {
		fields = x.Parameters
	}
	for _, f := range fields {
		p, e := decodeParameter(f)
		if e != nil {
			return Method{}, e
		}
		m.Parameters = append(m.Parameters, p)
	}
	return m, nil
}
func decodeParameter(b []byte) (Parameter, error) {
	var x struct {
		Name     string          `json:"name"`
		Type     json.RawMessage `json:"type"`
		Types    []string        `json:"types"`
		Required bool            `json:"required"`
	}
	if e := json.Unmarshal(b, &x); e != nil {
		return Parameter{}, e
	}
	p := Parameter{Name: x.Name, Required: x.Required}
	if len(x.Types) > 0 {
		p.Type = strings.Join(x.Types, " | ")
	} else if len(x.Type) > 0 {
		if e := json.Unmarshal(x.Type, &p.Type); e != nil {
			var ts []string
			if e2 := json.Unmarshal(x.Type, &ts); e2 != nil {
				return p, e
			}
			p.Type = strings.Join(ts, " | ")
		}
	}
	return p, nil
}

func Fetch(ctx context.Context, client *http.Client) (*Document, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, URL, nil)
	if e != nil {
		return nil, fmt.Errorf("create telegram schema request: %w", e)
	}
	req.Header.Set("Accept", "application/json")
	resp, e := client.Do(req)
	if e != nil {
		return nil, fmt.Errorf("fetch telegram schema: %w", e)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch telegram schema: unexpected HTTP status %s", resp.Status)
	}
	if resp.ContentLength > maxSchemaBytes {
		return nil, fmt.Errorf("telegram schema exceeds %d bytes", maxSchemaBytes)
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, maxSchemaBytes+1))
	if e != nil {
		return nil, fmt.Errorf("read telegram schema: %w", e)
	}
	if len(data) > maxSchemaBytes {
		return nil, fmt.Errorf("telegram schema exceeds %d bytes", maxSchemaBytes)
	}
	var d Document
	dec := json.NewDecoder(bytes.NewReader(data))
	if e = dec.Decode(&d); e != nil {
		return nil, fmt.Errorf("decode telegram schema: %w", e)
	}
	var extra any
	if e = dec.Decode(&extra); e != io.EOF {
		return nil, fmt.Errorf("decode telegram schema: trailing data")
	}
	if e = Validate(&d); e != nil {
		return nil, e
	}
	if !strings.HasPrefix(d.Version, "Bot API ") || strings.TrimSpace(strings.TrimPrefix(d.Version, "Bot API ")) == "" {
		return nil, fmt.Errorf("telegram schema has missing or unsupported version %q", d.Version)
	}
	return &d, nil
}
func Validate(d *Document) error {
	if d == nil || len(d.Methods) == 0 {
		return fmt.Errorf("telegram schema has no methods")
	}
	if len(d.Methods) > 1000 || len(d.Types) > 5000 {
		return fmt.Errorf("telegram schema exceeds definition count bounds")
	}
	seen := map[string]bool{}
	for _, m := range d.Methods {
		if strings.TrimSpace(m.Name) == "" {
			return fmt.Errorf("telegram schema contains a method with no name")
		}
		if seen[m.Name] {
			return fmt.Errorf("telegram schema contains duplicate method %q", m.Name)
		}
		seen[m.Name] = true
		if len(m.Parameters) > 256 {
			return fmt.Errorf("telegram schema method %q exceeds parameter count bound", m.Name)
		}
		params := map[string]bool{}
		for _, p := range m.Parameters {
			if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Type) == "" {
				return fmt.Errorf("telegram schema method %q has an incomplete parameter", m.Name)
			}
			if params[p.Name] {
				return fmt.Errorf("telegram schema method %q contains duplicate parameter %q", m.Name, p.Name)
			}
			params[p.Name] = true
		}
	}
	return nil
}
func Digest(data []byte) string { s := sha256.Sum256(data); return hex.EncodeToString(s[:]) }
