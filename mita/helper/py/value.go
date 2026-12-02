package py

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

type Value interface{}

type Pair struct {
	Key   string
	Value Value
}

type Dict struct {
	Pairs []Pair
}

func (d *Dict) Get(key string) (Value, bool) {
	for _, pair := range d.Pairs {
		if pair.Key == key {
			return pair.Value, true
		}
	}
	return nil, false
}

func (d *Dict) Set(key string, value Value) {
	for i, pair := range d.Pairs {
		if pair.Key == key {
			d.Pairs[i].Value = value
			return
		}
	}
	d.Pairs = append(d.Pairs, Pair{key, value})
}

type Float float64

func ParseValue(data []byte) (Value, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := parseValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("extra data")
	}
	return value, nil
}

func parseValue(decoder *json.Decoder) (Value, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch t := token.(type) {
	case json.Delim:
		switch t {
		case '{':
			dict := &Dict{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				value, err := parseValue(decoder)
				if err != nil {
					return nil, err
				}
				dict.Set(key.(string), value)
			}
			_, err := decoder.Token()
			return dict, err
		case '[':
			list := []Value{}
			for decoder.More() {
				value, err := parseValue(decoder)
				if err != nil {
					return nil, err
				}
				list = append(list, value)
			}
			_, err := decoder.Token()
			return list, err
		}
	case json.Number:
		text := t.String()
		if strings.ContainsAny(text, ".eE") {
			f, err := strconv.ParseFloat(text, 64)
			if err != nil && !errors.Is(err, strconv.ErrRange) {
				return nil, err
			}
			return Float(f), nil
		}
		if text == "-0" {
			return json.Number("0"), nil
		}
		return t, nil
	case string, bool, nil:
		return t, nil
	}
	return nil, fmt.Errorf("unexpected token %v", token)
}

func DumpsSorted(value Value) []byte {
	var b bytes.Buffer
	dump(&b, value, true, true, -1, 0)
	return b.Bytes()
}

func DumpIndented(value Value) []byte {
	var b bytes.Buffer
	dump(&b, value, false, false, 2, 0)
	b.WriteByte('\n')
	return b.Bytes()
}

func dump(b *bytes.Buffer, value Value, sortKeys, ascii bool, indent, depth int) {
	newline := func(level int) {
		if indent >= 0 {
			b.WriteByte('\n')
			b.WriteString(strings.Repeat(" ", indent*level))
		}
	}
	itemSep := ", "
	if indent >= 0 {
		itemSep = ","
	}
	switch v := value.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if v {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		b.WriteString(v.String())
	case int:
		b.WriteString(strconv.Itoa(v))
	case int64:
		b.WriteString(strconv.FormatInt(v, 10))
	case Float:
		b.WriteString(floatRepr(float64(v)))
	case float64:
		b.WriteString(floatRepr(v))
	case string:
		writeString(b, v, ascii)
	case []string:
		list := make([]Value, len(v))
		for i, item := range v {
			list[i] = item
		}
		dump(b, list, sortKeys, ascii, indent, depth)
	case []Value:
		if len(v) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				b.WriteString(itemSep)
			}
			newline(depth + 1)
			dump(b, item, sortKeys, ascii, indent, depth+1)
		}
		newline(depth)
		b.WriteByte(']')
	case *Dict:
		if len(v.Pairs) == 0 {
			b.WriteString("{}")
			return
		}
		pairs := v.Pairs
		if sortKeys {
			pairs = append([]Pair(nil), pairs...)
			sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].Key < pairs[j].Key })
		}
		b.WriteByte('{')
		for i, pair := range pairs {
			if i > 0 {
				b.WriteString(itemSep)
			}
			newline(depth + 1)
			writeString(b, pair.Key, ascii)
			b.WriteString(": ")
			dump(b, pair.Value, sortKeys, ascii, indent, depth+1)
		}
		newline(depth)
		b.WriteByte('}')
	default:
		panic(fmt.Sprintf("cannot dump %T", value))
	}
}

func writeString(b *bytes.Buffer, s string, ascii bool) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20 || (ascii && r == 0x7f):
				fmt.Fprintf(b, `\u%04x`, r)
			case ascii && r > 0x7f:
				if r > 0xffff {
					high, low := utf16.EncodeRune(r)
					fmt.Fprintf(b, `\u%04x\u%04x`, high, low)
				} else {
					fmt.Fprintf(b, `\u%04x`, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func floatRepr(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case math.IsNaN(f):
		return "NaN"
	}
	digits := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponent, _ := strings.Cut(digits, "e")
	exp, _ := strconv.Atoi(exponent)
	if exp < -4 || exp >= 16 {
		mantissa = strings.TrimSuffix(mantissa, ".0")
		sign := "+"
		if exp < 0 {
			sign, exp = "-", -exp
		}
		return fmt.Sprintf("%se%s%02d", mantissa, sign, exp)
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsAny(text, ".") {
		text += ".0"
	}
	return text
}

func (d *Dict) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	dump(&b, d, false, false, -1, 0)
	return b.Bytes(), nil
}
