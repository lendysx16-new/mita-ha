package py

import (
	"bytes"
	"encoding/json"
	"errors"
)

type Object struct {
	keys   []string
	values map[string]json.RawMessage
}

func NewObject() *Object {
	return &Object{values: map[string]json.RawMessage{}}
}

func ParseObject(raw json.RawMessage) (*Object, error) {
	if Kind(raw) != '{' {
		return nil, errors.New("not a JSON object")
	}
	object := NewObject()
	return object, json.Unmarshal(raw, object)
}

func (o *Object) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return errors.New("not a JSON object")
	}
	if o.values == nil {
		o.values = map[string]json.RawMessage{}
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		o.Set(token.(string), value)
	}
	_, err = decoder.Token()
	return err
}

func (o *Object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(Marshal(key))
		b.WriteByte(':')
		b.Write(o.values[key])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (o *Object) Has(key string) bool {
	_, ok := o.values[key]
	return ok
}

func (o *Object) Get(key string) json.RawMessage {
	return o.values[key]
}

func (o *Object) Set(key string, value json.RawMessage) {
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *Object) SetValue(key string, value any) {
	o.Set(key, Marshal(value))
}

func (o *Object) Delete(key string) {
	if _, ok := o.values[key]; !ok {
		return
	}
	delete(o.values, key)
	for i, k := range o.keys {
		if k == key {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

func (o *Object) Keys() []string {
	return append([]string(nil), o.keys...)
}

func (o *Object) Len() int {
	return len(o.keys)
}

func (o *Object) Copy() *Object {
	copied := NewObject()
	for _, key := range o.keys {
		copied.Set(key, o.values[key])
	}
	return copied
}

func (o *Object) Object(key string) *Object {
	object, err := ParseObject(o.values[key])
	if err != nil {
		return NewObject()
	}
	return object
}
