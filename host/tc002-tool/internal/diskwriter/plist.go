package diskwriter

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// parsePlist decodes an XML property list into maps, slices, strings,
// int64, float64 and bool values. It covers what `diskutil -plist` prints and
// avoids a third-party plist dependency.
func parsePlist(b []byte) (any, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = true
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("plist: %w", err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			if se.Name.Local != "plist" {
				return nil, fmt.Errorf("plist: unexpected root <%s>", se.Name.Local)
			}
			v, err := plistNext(d)
			if err != nil {
				return nil, err
			}
			return v, nil
		}
	}
}

var errPlistEnd = errors.New("plist: end of container")

// plistNext reads the next value, or returns errPlistEnd at a closing tag.
func plistNext(d *xml.Decoder) (any, error) {
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("plist: %w", err)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return nil, errPlistEnd
		case xml.StartElement:
			return plistValue(d, t)
		}
	}
}

func plistValue(d *xml.Decoder, se xml.StartElement) (any, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, fmt.Errorf("plist: %w", err)
			}
			if _, ok := tok.(xml.EndElement); ok {
				return m, nil
			}
			ks, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			if ks.Name.Local != "key" {
				return nil, fmt.Errorf("plist: expected <key>, got <%s>", ks.Name.Local)
			}
			key, err := plistText(d)
			if err != nil {
				return nil, err
			}
			v, err := plistNext(d)
			if err != nil {
				return nil, fmt.Errorf("plist: value for %q: %w", key, err)
			}
			m[key] = v
		}
	case "array":
		list := []any{}
		for {
			v, err := plistNext(d)
			if errors.Is(err, errPlistEnd) {
				return list, nil
			}
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, fmt.Errorf("plist: %w", err)
		}
		return se.Name.Local == "true", nil
	case "string", "date", "data":
		return plistText(d)
	case "integer":
		s, err := plistText(d)
		if err != nil {
			return nil, err
		}
		s = strings.TrimSpace(s)
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			// ioreg prints unsigned 64-bit values such as 0xffffffffffffffff
			// in decimal; keep them approximately rather than fail.
			if u, uerr := strconv.ParseUint(s, 10, 64); uerr == nil {
				return float64(u), nil
			}
			return nil, fmt.Errorf("plist: integer %q: %w", s, err)
		}
		return n, nil
	case "real":
		s, err := plistText(d)
		if err != nil {
			return nil, err
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return nil, fmt.Errorf("plist: real %q: %w", s, err)
		}
		return f, nil
	}
	return nil, fmt.Errorf("plist: unsupported element <%s>", se.Name.Local)
}

func plistText(d *xml.Decoder) (string, error) {
	var sb strings.Builder
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return "", errors.New("plist: unexpected end of document")
		}
		if err != nil {
			return "", fmt.Errorf("plist: %w", err)
		}
		switch t := tok.(type) {
		case xml.CharData:
			sb.Write(t)
		case xml.EndElement:
			return sb.String(), nil
		case xml.StartElement:
			return "", fmt.Errorf("plist: unexpected <%s> inside text", t.Name.Local)
		}
	}
}

type plistDict map[string]any

func asDict(v any) plistDict {
	m, _ := v.(map[string]any)
	return m
}

func (m plistDict) str(key string) string {
	s, _ := m[key].(string)
	return s
}

func (m plistDict) num(key string) int64 {
	switch n := m[key].(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

func (m plistDict) flag(key string) (value, ok bool) {
	value, ok = m[key].(bool)
	return
}

func (m plistDict) list(key string) []plistDict {
	raw, _ := m[key].([]any)
	out := make([]plistDict, 0, len(raw))
	for _, v := range raw {
		if d := asDict(v); d != nil {
			out = append(out, d)
		}
	}
	return out
}

func (m plistDict) strings(key string) []string {
	raw, _ := m[key].([]any)
	var out []string
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
