// Package einvoice reads FatturaPA XML files (plain or signed .p7m), maps
// them to Fatture in Cloud documents and recognizes the parties against the
// selected company. It is a faithful port of the fic 1.x importer.
package einvoice

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// OMap is a JSON object that keeps the insertion order of its keys, like a
// PHP associative array.
type OMap struct {
	keys []string
	vals map[string]any
}

// NewOMap returns an empty ordered map.
func NewOMap() *OMap { return &OMap{vals: map[string]any{}} }

// Set adds or replaces a key (a replaced key keeps its position).
func (o *OMap) Set(k string, v any) *OMap {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

// Get returns the value of a key.
func (o *OMap) Get(k string) (any, bool) {
	if o == nil {
		return nil, false
	}
	v, ok := o.vals[k]
	return v, ok
}

// Keys returns the keys in order.
func (o *OMap) Keys() []string {
	if o == nil {
		return nil
	}
	return append([]string(nil), o.keys...)
}

// Len returns the number of keys.
func (o *OMap) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// MarshalJSON writes the keys in insertion order.
func (o *OMap) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		vb, err := marshalNoEscape(o.vals[k])
		if err != nil {
			return nil, err
		}
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// filtered builds an OMap from key/value pairs, dropping what the 1.x
// array_filter calls dropped (strict comparison with null, the empty
// string and the empty array): nil, "", empty slices and empty maps.
// false and 0 are kept.
func filtered(kv ...any) *OMap {
	o := NewOMap()
	for i := 0; i+1 < len(kv); i += 2 {
		v := kv[i+1]
		if isEmpty(v) {
			continue
		}
		o.Set(kv[i].(string), v)
	}
	return o
}

// isEmpty reports nil, "", [] and {} (including typed nil pointers).
func isEmpty(v any) bool {
	if v == nil {
		return true
	}
	switch t := v.(type) {
	case string:
		return t == ""
	case *OMap:
		return t == nil || t.Len() == 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		return rv.IsNil()
	case reflect.Slice, reflect.Map:
		return rv.Len() == 0
	}
	return false
}

// fv turns an optional float into a value for filtered (nil when absent).
func fv(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func fp(f float64) *float64 { return &f }

// phpTrim trims the characters PHP's trim() removes.
func phpTrim(s string) string { return strings.Trim(s, " \t\n\r\x00\x0b") }

var leadingNumber = regexp.MustCompile(`^[ \t\n\r\v\f]*[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?`)

// phpFloat converts like PHP's (float) cast: the leading number, or 0.
func phpFloat(s string) float64 {
	m := leadingNumber.FindString(s)
	if m == "" {
		return 0
	}
	f, err := strconv.ParseFloat(strings.TrimLeft(m, " \t\n\r\v\f"), 64)
	if err != nil {
		return 0
	}
	return f
}

// toFloat converts a decoded JSON value like PHP's (float) cast.
func toFloat(v any) float64 {
	switch t := v.(type) {
	case nil:
		return 0
	case float64:
		return t
	case json.Number:
		return phpFloat(string(t))
	case string:
		return phpFloat(t)
	case bool:
		if t {
			return 1
		}
		return 0
	case int:
		return float64(t)
	case int64:
		return float64(t)
	}
	return 0
}

// toString converts a decoded JSON value like PHP's (string) cast.
func toString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return string(t)
	case float64:
		return phpFloatString(t)
	case bool:
		if t {
			return "1"
		}
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// phpFloatString formats a float like PHP string interpolation (precision 14).
func phpFloatString(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatFloat(f, 'f', 0, 64)
	}
	return strconv.FormatFloat(f, 'g', 14, 64)
}

// phpRound rounds half away from zero to the given decimals, like round().
func phpRound(f float64, places int) float64 {
	p := math.Pow(10, float64(places))
	v := f * p
	// Pre-round to 15 significant digits to absorb binary noise (PHP does
	// the same before rounding).
	if pre, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 15, 64), 64); err == nil {
		v = pre
	}
	return math.Round(v) / p
}

// asciiUpper is PHP 8's locale-independent strtoupper.
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

// similarText ports PHP's similar_text and returns the percentage.
func similarText(a, b string) float64 {
	if len(a)+len(b) == 0 {
		return 0
	}
	sim := similarChars(a, b)
	return float64(sim) * 2 * 100 / float64(len(a)+len(b))
}

func similarChars(a, b string) int {
	pos1, pos2, max := 0, 0, 0
	for i := 0; i < len(a); i++ {
		for j := 0; j < len(b); j++ {
			k := 0
			for i+k < len(a) && j+k < len(b) && a[i+k] == b[j+k] {
				k++
			}
			if k > max {
				pos1, pos2, max = i, j, k
			}
		}
	}
	if max == 0 {
		return 0
	}
	sum := max
	if pos1 > 0 && pos2 > 0 {
		sum += similarChars(a[:pos1], b[:pos2])
	}
	if pos1+max < len(a) && pos2+max < len(b) {
		sum += similarChars(a[pos1+max:], b[pos2+max:])
	}
	return sum
}

// decodeJSON decodes keeping numbers exact (ids stay integers).
func decodeJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(v)
}

// getPath walks nested JSON objects ("data", "companies").
func getPath(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}
