// Package pyjson writes JSON as the Python service's response models do. It differs from
// encoding/json in two ways: a float is always written as a float (1.0, never 1), and <, > and &
// are not escaped.
//
// The difference between `1` and `1.0` is invisible to JavaScript but not to a typed client, which
// may refuse an integer where it was promised a float.
package pyjson

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Marshal returns v as JSON. Struct tags, omitempty, embedded structs and Marshalers behave as
// in encoding/json; two embedded fields of the same name are not resolved, both are written.
func Marshal(v any) ([]byte, error) {
	w := &writer{}
	w.std = json.NewEncoder(&w.buf)
	w.std.SetEscapeHTML(false)
	if err := w.value(reflect.ValueOf(v)); err != nil {
		return nil, err
	}
	return w.buf.Bytes(), nil
}

var errNotFinite = errors.New("pyjson: a number JSON cannot hold")

// AppendFloat appends f in pydantic's form: positional from 1e-5 up to 1e16, with an unpadded
// exponent outside that.
func AppendFloat(dst []byte, f float64) ([]byte, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, errNotFinite
	}
	scientific := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, power, _ := strings.Cut(scientific, "e")
	exponent, _ := strconv.Atoi(power)
	if f == 0 || (exponent >= -5 && exponent < 16) {
		start := len(dst)
		dst = strconv.AppendFloat(dst, f, 'f', -1, 64)
		if !bytes.ContainsRune(dst[start:], '.') {
			dst = append(dst, '.', '0')
		}
		return dst, nil
	}
	dst = append(dst, mantissa...)
	dst = append(dst, 'e')
	if exponent > 0 {
		dst = append(dst, '+')
	}
	return strconv.AppendInt(dst, int64(exponent), 10), nil
}

type writer struct {
	buf bytes.Buffer
	std *json.Encoder // writes into buf
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

func marshals(t reflect.Type) bool {
	return t.Implements(jsonMarshaler) || t.Implements(textMarshaler)
}

// standard hands v to encoding/json: strings, integers, booleans and whatever writes itself.
func (w *writer) standard(v reflect.Value) error {
	if err := w.std.Encode(v.Interface()); err != nil {
		return err
	}
	w.buf.Truncate(w.buf.Len() - 1) // the encoder's newline
	return nil
}

func (w *writer) value(v reflect.Value) error {
	if !v.IsValid() {
		w.buf.WriteString("null")
		return nil
	}
	if marshals(v.Type()) && v.Kind() != reflect.Interface {
		return w.standard(v)
	}
	if v.Kind() != reflect.Pointer && v.CanAddr() && marshals(reflect.PointerTo(v.Type())) {
		return w.standard(v.Addr())
	}
	switch v.Kind() {
	case reflect.Float32, reflect.Float64:
		out, err := AppendFloat(w.buf.AvailableBuffer(), v.Float())
		if err != nil {
			return err
		}
		w.buf.Write(out)
		return nil
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			w.buf.WriteString("null")
			return nil
		}
		return w.value(v.Elem())
	case reflect.Struct:
		w.buf.WriteByte('{')
		first := true
		if err := w.fields(v, &first); err != nil {
			return err
		}
		w.buf.WriteByte('}')
		return nil
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || marshals(v.Type().Key()) {
			return w.standard(v)
		}
		return w.object(v)
	case reflect.Slice:
		if v.IsNil() {
			w.buf.WriteString("null")
			return nil
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return w.standard(v) // base64
		}
		return w.array(v)
	case reflect.Array:
		return w.array(v)
	default:
		return w.standard(v)
	}
}

func (w *writer) array(v reflect.Value) error {
	w.buf.WriteByte('[')
	for i := range v.Len() {
		if i > 0 {
			w.buf.WriteByte(',')
		}
		if err := w.value(v.Index(i)); err != nil {
			return err
		}
	}
	w.buf.WriteByte(']')
	return nil
}

func (w *writer) object(v reflect.Value) error {
	if v.IsNil() {
		w.buf.WriteString("null")
		return nil
	}
	keys := v.MapKeys()
	slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
	w.buf.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			w.buf.WriteByte(',')
		}
		if err := w.standard(key); err != nil {
			return err
		}
		w.buf.WriteByte(':')
		if err := w.value(v.MapIndex(key)); err != nil {
			return err
		}
	}
	w.buf.WriteByte('}')
	return nil
}

func (w *writer) fields(v reflect.Value, first *bool) error {
	t := v.Type()
	for i := range t.NumField() {
		field := t.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" {
			embedded := v.Field(i)
			if embedded.Kind() == reflect.Pointer {
				if embedded.IsNil() {
					continue
				}
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				if err := w.fields(embedded, first); err != nil {
					return err
				}
				continue
			}
		}
		if !field.IsExported() {
			continue
		}
		value := v.Field(i)
		if slices.Contains(strings.Split(options, ","), "omitempty") && empty(value) {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if !*first {
			w.buf.WriteByte(',')
		}
		*first = false
		if err := w.standard(reflect.ValueOf(name)); err != nil {
			return err
		}
		w.buf.WriteByte(':')
		if err := w.value(value); err != nil {
			return err
		}
	}
	return nil
}

// empty is what omitempty leaves out.
func empty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Struct:
		return false
	default:
		return v.IsZero()
	}
}
