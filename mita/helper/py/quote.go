package py

import (
	"strings"
	"unicode/utf8"
)

func (u URL) Password() string {
	if !u.HasPassword() {
		return ""
	}
	_, secret, _ := strings.Cut(u.Netloc[:strings.LastIndexByte(u.Netloc, '@')], ":")
	return secret
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func Unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := unhex(s[i+1])
			lo, ok2 := unhex(s[i+2])
			if ok1 && ok2 {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	var text strings.Builder
	for len(out) > 0 {
		r, size := utf8.DecodeRune(out)
		text.WriteRune(r)
		out = out[size:]
	}
	return text.String()
}

func ParseQS(query string) map[string]string {
	result := map[string]string{}
	for _, pair := range strings.Split(query, "&") {
		if pair == "" {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		key = Unquote(strings.ReplaceAll(key, "+", " "))
		result[key] = Unquote(strings.ReplaceAll(value, "+", " "))
	}
	return result
}
