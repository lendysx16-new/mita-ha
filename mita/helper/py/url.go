package py

import (
	"errors"
	"strconv"
	"strings"
)

type URL struct {
	Scheme, Netloc, Path, Query, Fragment string
}

func SplitURL(raw string) (URL, error) {
	raw = strings.TrimLeftFunc(raw, func(r rune) bool { return r <= ' ' })
	raw = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(raw)
	var u URL
	if i := strings.IndexByte(raw, ':'); i > 0 && isASCIILetter(raw[0]) {
		valid := true
		for _, c := range []byte(raw[:i]) {
			if !isASCIILetter(c) && !(c >= '0' && c <= '9') && c != '+' && c != '-' && c != '.' {
				valid = false
				break
			}
		}
		if valid {
			u.Scheme, raw = strings.ToLower(raw[:i]), raw[i+1:]
		}
	}
	if strings.HasPrefix(raw, "//") {
		end := len(raw)
		if i := strings.IndexAny(raw[2:], "/?#"); i >= 0 {
			end = i + 2
		}
		u.Netloc, raw = raw[2:end], raw[end:]
		if err := checkNetloc(u.Netloc); err != nil {
			return URL{}, err
		}
		if strings.Contains(u.Netloc, "[") != strings.Contains(u.Netloc, "]") {
			return URL{}, errors.New("Invalid IPv6 URL")
		}
	}
	if i := strings.IndexByte(raw, '#'); i >= 0 {
		raw, u.Fragment = raw[:i], raw[i+1:]
	}
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		raw, u.Query = raw[:i], raw[i+1:]
	}
	u.Path = raw
	return u, nil
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func (u URL) HasUserinfo() bool {
	return strings.Contains(u.Netloc, "@")
}

func (u URL) Username() string {
	if !u.HasUserinfo() {
		return ""
	}
	userinfo := u.Netloc[:strings.LastIndexByte(u.Netloc, '@')]
	name, _, _ := strings.Cut(userinfo, ":")
	return name
}

func (u URL) HasPassword() bool {
	if !u.HasUserinfo() {
		return false
	}
	return strings.Contains(u.Netloc[:strings.LastIndexByte(u.Netloc, '@')], ":")
}

func (u URL) hostinfo() (string, string) {
	hostinfo := u.Netloc[strings.LastIndexByte(u.Netloc, '@')+1:]
	if _, bracketed, ok := strings.Cut(hostinfo, "["); ok {
		host, rest, _ := strings.Cut(bracketed, "]")
		_, port, _ := strings.Cut(rest, ":")
		return host, port
	}
	host, port, _ := strings.Cut(hostinfo, ":")
	return host, port
}

func (u URL) Hostname() string {
	host, _ := u.hostinfo()
	return strings.ToLower(host)
}

func (u URL) Port() (int, bool, error) {
	_, port := u.hostinfo()
	if port == "" {
		return 0, false, nil
	}
	for _, c := range []byte(port) {
		if c < '0' || c > '9' {
			return 0, false, errors.New("Port could not be cast to integer value as " + Repr(port))
		}
	}
	value, err := strconv.Atoi(port)
	if err != nil || value > 65535 {
		return 0, false, errors.New("Port out of range 0-65535")
	}
	return value, true, nil
}

var nfkcSeparators = map[rune]bool{
	'\uff0f': true, '\uff1f': true, '\uff03': true, '\uff20': true, '\uff1a': true,
	'\ufe55': true, '\ufe56': true, '\ufe5f': true, '\ufe6b': true, '\ufe13': true, '\ufe16': true,
	'\u2100': true, '\u2101': true, '\u2105': true, '\u2106': true, '\u2047': true, '\u2048': true, '\u2049': true, '\u2a74': true,
}

func checkNetloc(netloc string) error {
	for _, r := range netloc {
		if nfkcSeparators[r] {
			return errors.New("netloc " + Repr(netloc) + " contains invalid characters under NFKC normalization")
		}
	}
	return nil
}
