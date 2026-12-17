package einvoice

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
)

// ExtractP7M returns the XML signed inside a CAdES .p7m file (PKCS#7
// SignedData with the content attached). The signature is not verified at
// all: unlike 1.x, whose openssl smime -verify -noverify skipped only the
// certificate chain and still rejected content changed after signing, a
// tampered file is accepted. DER, BER with indefinite lengths and base64
// (with or without PEM armor) are accepted.
func ExtractP7M(data []byte) ([]byte, error) {
	der := data
	if len(bytes.TrimSpace(der)) > 0 && bytes.TrimSpace(der)[0] != 0x30 {
		decoded, err := decodeBase64Armored(der)
		if err != nil {
			return nil, errors.New("not a PKCS#7 signed file (neither binary nor base64)")
		}
		der = decoded
	}
	content, err := signedContent(der)
	if err != nil {
		return nil, err
	}
	return content, nil
}

func decodeBase64Armored(data []byte) ([]byte, error) {
	var b strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "-----") {
			continue
		}
		b.WriteString(line)
	}
	s := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' {
			return -1
		}
		return r
	}, b.String())
	if out, err := base64.StdEncoding.DecodeString(s); err == nil {
		return out, nil
	}
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
}

// tlv is one BER element.
type tlv struct {
	class       int
	constructed bool
	tag         int
	content     []byte // primitive content, or the raw children for constructed
	children    []tlv
}

var errBER = errors.New("malformed PKCS#7 structure")

// parseTLV reads one element from data and returns it with the rest.
func parseTLV(data []byte, depth int) (tlv, []byte, error) {
	if depth > 64 || len(data) < 2 {
		return tlv{}, nil, errBER
	}
	var t tlv
	b := data[0]
	t.class = int(b >> 6)
	t.constructed = b&0x20 != 0
	t.tag = int(b & 0x1f)
	i := 1
	if t.tag == 0x1f {
		t.tag = 0
		for {
			if i >= len(data) {
				return tlv{}, nil, errBER
			}
			c := data[i]
			i++
			t.tag = t.tag<<7 | int(c&0x7f)
			if c&0x80 == 0 {
				break
			}
		}
	}
	if i >= len(data) {
		return tlv{}, nil, errBER
	}
	l := data[i]
	i++
	if l == 0x80 {
		// Indefinite length: children until the end-of-contents marker.
		if !t.constructed {
			return tlv{}, nil, errBER
		}
		rest := data[i:]
		for {
			if len(rest) >= 2 && rest[0] == 0 && rest[1] == 0 {
				return t, rest[2:], nil
			}
			child, r, err := parseTLV(rest, depth+1)
			if err != nil {
				return tlv{}, nil, err
			}
			t.children = append(t.children, child)
			rest = r
		}
	}
	length := int(l)
	if l&0x80 != 0 {
		n := int(l & 0x7f)
		if n == 0 || n > 4 || i+n > len(data) {
			return tlv{}, nil, errBER
		}
		length = 0
		for _, c := range data[i : i+n] {
			length = length<<8 | int(c)
		}
		i += n
	}
	if length < 0 || i+length > len(data) {
		return tlv{}, nil, errBER
	}
	t.content = data[i : i+length]
	if t.constructed {
		rest := t.content
		for len(rest) > 0 {
			child, r, err := parseTLV(rest, depth+1)
			if err != nil {
				return tlv{}, nil, err
			}
			t.children = append(t.children, child)
			rest = r
		}
	}
	return t, data[i+length:], nil
}

// octets returns the bytes of an OCTET STRING, joining the chunks of a
// constructed one.
func (t tlv) octets() []byte {
	if !t.constructed {
		return t.content
	}
	var out []byte
	for _, c := range t.children {
		out = append(out, c.octets()...)
	}
	return out
}

var oidSignedData = []byte{0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x07, 0x02}

// signedContent walks ContentInfo → [0] SignedData → encapContentInfo →
// [0] eContent.
func signedContent(der []byte) ([]byte, error) {
	ci, _, err := parseTLV(der, 0)
	if err != nil {
		return nil, err
	}
	if ci.tag != 0x10 || len(ci.children) < 2 || ci.children[0].tag != 0x06 || !bytes.Equal(ci.children[0].content, oidSignedData) {
		return nil, errors.New("not a PKCS#7 signed file")
	}
	explicit := ci.children[1]
	if explicit.class != 2 || len(explicit.children) == 0 {
		return nil, errBER
	}
	sd := explicit.children[0]
	// version, digestAlgorithms, encapContentInfo, ...
	if sd.tag != 0x10 || len(sd.children) < 3 {
		return nil, errBER
	}
	eci := sd.children[2]
	if eci.tag != 0x10 || len(eci.children) < 2 {
		return nil, errors.New("the signed file does not contain the document (detached signature)")
	}
	wrap := eci.children[1]
	if wrap.class != 2 || len(wrap.children) == 0 {
		return nil, errBER
	}
	content := wrap.children[0].octets()
	if len(content) == 0 {
		return nil, errors.New("the signed file contains an empty document")
	}
	return content, nil
}
