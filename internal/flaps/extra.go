package flaps

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// Extra holds the members of a JSON object that its Go type does not model,
// keyed by name as the client sent them and kept as raw JSON.
//
// mudflaps models only the machine-config fields it acts on. Everything else a
// client sends — config.files, config.init, stop_config, checks,
// services[].autostop, ports[].force_https, and whatever the real API adds
// next — rides in Extra on the object it belongs to and is written back
// unchanged, so a config reads back as it was written without mudflaps
// mirroring every field of the real API.
type Extra map[string]json.RawMessage

// Clone returns a deep copy of e, or nil for a nil e.
func (e Extra) Clone() Extra {
	if e == nil {
		return nil
	}
	out := make(Extra, len(e))
	for k, v := range e {
		out[k] = slices.Clone(v)
	}
	return out
}

// decodeWithExtra decodes the JSON object data into known — a pointer to a
// flat struct type without JSON methods of its own — and stores in *extra
// every member none of known's fields claims. Member names match fields
// case-insensitively, as encoding/json does. A JSON null leaves both untouched.
func decodeWithExtra(data []byte, known any, extra *Extra) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(data, known); err != nil {
		return err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	names := fieldNames(reflect.TypeOf(known).Elem())
	*extra = nil
	for k, v := range members {
		if names[strings.ToLower(k)] {
			continue
		}
		if *extra == nil {
			*extra = make(Extra)
		}
		(*extra)[k] = v
	}
	return nil
}

// encodeWithExtra encodes known — a flat struct value without JSON methods of
// its own — and appends the members of extra after its fields, sorted by name.
// A member whose name one of known's fields claims is skipped: the modeled
// field always wins.
func encodeWithExtra(known any, extra Extra) ([]byte, error) {
	b, err := json.Marshal(known)
	if err != nil || len(extra) == 0 {
		return b, err
	}
	names := fieldNames(reflect.TypeOf(known))
	var buf bytes.Buffer
	buf.Write(b[:len(b)-1]) // the object without its closing brace
	wrote := len(b) > len("{}")
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		if names[strings.ToLower(k)] {
			continue
		}
		key, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		if wrote {
			buf.WriteByte(',')
		}
		buf.Write(key)
		buf.WriteByte(':')
		if v := extra[k]; len(v) > 0 {
			buf.Write(v)
		} else {
			buf.WriteString("null")
		}
		wrote = true
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// fieldNamesCache maps a struct type to the lower-cased JSON names of its
// fields.
var fieldNamesCache sync.Map

// fieldNames returns the lower-cased JSON member names the fields of struct
// type t claim. Embedded structs are not flattened; the wire types that carry
// an Extra have none.
func fieldNames(t reflect.Type) map[string]bool {
	if v, ok := fieldNamesCache.Load(t); ok {
		return v.(map[string]bool)
	}
	names := make(map[string]bool, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		names[strings.ToLower(name)] = true
	}
	fieldNamesCache.Store(t, names)
	return names
}

// The machine-config types keep their unmodelled members in Extra. Each method
// decodes or encodes through a local copy of the type that has no JSON methods,
// so encoding/json handles the modelled fields as usual (nested config types
// recurse into their own methods).

// UnmarshalJSON decodes a machine config, keeping unmodelled members in Extra.
func (c *MachineConfig) UnmarshalJSON(data []byte) error {
	type machineConfig MachineConfig
	return decodeWithExtra(data, (*machineConfig)(c), &c.Extra)
}

// MarshalJSON encodes a machine config with its Extra members.
func (c MachineConfig) MarshalJSON() ([]byte, error) {
	type machineConfig MachineConfig
	return encodeWithExtra(machineConfig(c), c.Extra)
}

// UnmarshalJSON decodes a mount, keeping unmodelled members in Extra.
func (m *MachineMount) UnmarshalJSON(data []byte) error {
	type machineMount MachineMount
	return decodeWithExtra(data, (*machineMount)(m), &m.Extra)
}

// MarshalJSON encodes a mount with its Extra members.
func (m MachineMount) MarshalJSON() ([]byte, error) {
	type machineMount MachineMount
	return encodeWithExtra(machineMount(m), m.Extra)
}

// UnmarshalJSON decodes a guest, keeping unmodelled members in Extra.
func (g *MachineGuest) UnmarshalJSON(data []byte) error {
	type machineGuest MachineGuest
	return decodeWithExtra(data, (*machineGuest)(g), &g.Extra)
}

// MarshalJSON encodes a guest with its Extra members.
func (g MachineGuest) MarshalJSON() ([]byte, error) {
	type machineGuest MachineGuest
	return encodeWithExtra(machineGuest(g), g.Extra)
}

// UnmarshalJSON decodes a service, keeping unmodelled members in Extra.
func (s *Service) UnmarshalJSON(data []byte) error {
	type service Service
	return decodeWithExtra(data, (*service)(s), &s.Extra)
}

// legacyAutostop maps the autostop strings real flaps still answers with the
// legacy booleans, for backward compatibility with older clients.
var legacyAutostop = map[string]json.RawMessage{
	"off":  json.RawMessage("false"),
	"stop": json.RawMessage("true"),
}

// MarshalJSON encodes a service with its Extra members. Like real flaps, it
// answers an autostop of "off" or "stop" with the legacy booleans false and
// true; "suspend" and booleans read back unchanged. Extra itself keeps the form
// the client sent.
func (s Service) MarshalJSON() ([]byte, error) {
	type service Service
	extra := s.Extra
	var autostop string
	if json.Unmarshal(extra["autostop"], &autostop) == nil {
		if legacy, ok := legacyAutostop[autostop]; ok {
			extra = maps.Clone(extra)
			extra["autostop"] = legacy
		}
	}
	return encodeWithExtra(service(s), extra)
}

// UnmarshalJSON decodes a port, keeping unmodelled members in Extra.
func (p *Port) UnmarshalJSON(data []byte) error {
	type port Port
	return decodeWithExtra(data, (*port)(p), &p.Extra)
}

// MarshalJSON encodes a port with its Extra members.
func (p Port) MarshalJSON() ([]byte, error) {
	type port Port
	return encodeWithExtra(port(p), p.Extra)
}

// UnmarshalJSON decodes a restart policy, keeping unmodelled members in Extra.
func (r *Restart) UnmarshalJSON(data []byte) error {
	type restart Restart
	return decodeWithExtra(data, (*restart)(r), &r.Extra)
}

// MarshalJSON encodes a restart policy with its Extra members.
func (r Restart) MarshalJSON() ([]byte, error) {
	type restart Restart
	return encodeWithExtra(restart(r), r.Extra)
}
