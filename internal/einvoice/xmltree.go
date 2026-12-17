package einvoice

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// node is an XML element. Names are local (namespaces ignored), like the
// local-name() XPath queries of 1.x.
type node struct {
	Name     string
	Space    string
	Attrs    map[string]string
	Children []*node
	parts    []any // string or *node, in document order, for textContent
}

// TextContent returns the concatenated text of the element and its
// descendants (DOM textContent).
func (n *node) TextContent() string {
	var b strings.Builder
	n.writeText(&b)
	return b.String()
}

func (n *node) writeText(b *strings.Builder) {
	for _, p := range n.parts {
		switch t := p.(type) {
		case string:
			b.WriteString(t)
		case *node:
			t.writeText(b)
		}
	}
}

// all returns the descendants reached by following the child names in
// order, in document order.
func (n *node) all(path ...string) []*node {
	if n == nil {
		return nil
	}
	if len(path) == 0 {
		return []*node{n}
	}
	var out []*node
	for _, c := range n.Children {
		if c.Name == path[0] {
			out = append(out, c.all(path[1:]...)...)
		}
	}
	return out
}

// first returns the first element of all(path), or nil.
func (n *node) first(path ...string) *node {
	if l := n.all(path...); len(l) > 0 {
		return l[0]
	}
	return nil
}

// str is XPath string(path): the trimmed text of the first match, or "".
func (n *node) str(path ...string) string {
	f := n.first(path...)
	if f == nil {
		return ""
	}
	return phpTrim(f.TextContent())
}

// strs returns the trimmed, non-empty texts of every match.
func (n *node) strs(path ...string) []string {
	out := []string{}
	for _, e := range n.all(path...) {
		if v := phpTrim(e.TextContent()); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// dec is the 1.x decimal(): nil when empty, otherwise (float) with a comma
// accepted as decimal separator.
func (n *node) dec(path ...string) *float64 {
	v := n.str(path...)
	if v == "" {
		return nil
	}
	return fp(phpFloat(strings.ReplaceAll(v, ",", ".")))
}

// toArray ports elementToArray: a leaf becomes its trimmed text, an element
// with children an ordered map (repeated names become lists).
func (n *node) toArray() any {
	if len(n.Children) == 0 {
		return phpTrim(n.TextContent())
	}
	o := NewOMap()
	for _, c := range n.Children {
		v := c.toArray()
		if cur, ok := o.Get(c.Name); ok {
			list, isList := cur.([]any)
			if !isList {
				list = []any{cur}
			}
			o.Set(c.Name, append(list, v))
			continue
		}
		o.Set(c.Name, v)
	}
	return o
}

// parseXML reads a document into a tree and returns its root element.
func parseXML(data []byte) (*node, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.CharsetReader = charsetReader
	var stack []*node
	var root *node
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{Name: t.Name.Local, Space: t.Name.Space, Attrs: map[string]string{}}
			for _, a := range t.Attr {
				n.Attrs[a.Name.Local] = a.Value
			}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.Children = append(p.Children, n)
				p.parts = append(p.parts, n)
			} else if root == nil {
				root = n
			} else {
				return nil, fmt.Errorf("more than one root element")
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.parts = append(p.parts, string(t))
			}
		}
	}
	if root == nil {
		return nil, fmt.Errorf("no root element")
	}
	return root, nil
}

// charsetReader supports the single-byte encodings FatturaPA files declare
// besides UTF-8.
func charsetReader(label string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1":
		return decodeSingleByte(input, nil)
	case "iso-8859-15", "iso8859-15", "latin-9", "latin9":
		return decodeSingleByte(input, latin9)
	case "windows-1252", "cp1252":
		return decodeSingleByte(input, cp1252)
	}
	return nil, fmt.Errorf("unsupported XML encoding %q", label)
}

// decodeSingleByte decodes a Latin-1 based encoding: each byte is the code
// point of the same value, except those in table.
func decodeSingleByte(input io.Reader, table map[byte]rune) (io.Reader, error) {
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 0, len(data)*2)
	for _, c := range data {
		r, ok := table[c]
		if !ok {
			r = rune(c)
		}
		buf = utf8.AppendRune(buf, r)
	}
	return bytes.NewReader(buf), nil
}

// cp1252 holds the windows-1252 bytes that differ from Latin-1 (0x81, 0x8D,
// 0x8F, 0x90 and 0x9D are unassigned and kept as is).
var cp1252 = map[byte]rune{
	0x80: '\u20AC', 0x82: '\u201A', 0x83: '\u0192', 0x84: '\u201E', 0x85: '\u2026', 0x86: '\u2020', 0x87: '\u2021',
	0x88: '\u02C6', 0x89: '\u2030', 0x8A: '\u0160', 0x8B: '\u2039', 0x8C: '\u0152', 0x8E: '\u017D',
	0x91: '\u2018', 0x92: '\u2019', 0x93: '\u201C', 0x94: '\u201D', 0x95: '\u2022', 0x96: '\u2013', 0x97: '\u2014',
	0x98: '\u02DC', 0x99: '\u2122', 0x9A: '\u0161', 0x9B: '\u203A', 0x9C: '\u0153', 0x9E: '\u017E', 0x9F: '\u0178',
}

// latin9 holds the iso-8859-15 bytes that differ from Latin-1.
var latin9 = map[byte]rune{
	0xA4: '\u20AC', 0xA6: '\u0160', 0xA8: '\u0161', 0xB4: '\u017D', 0xB8: '\u017E', 0xBC: '\u0152', 0xBD: '\u0153', 0xBE: '\u0178',
}
