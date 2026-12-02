package settings

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

var (
	contactEmailPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._%+-]*@[A-Za-z0-9.-]+$`)
	logLevels           = []string{"FATAL", "ERROR", "WARN", "INFO", "DEBUG", "TRACE"}
)

func ParseInt(body *py.Object, key string, fallback int64, minimum, maximum int64) (int64, error) {
	if !body.Has(key) {
		return fallback, nil
	}
	raw := body.Get(key)
	value, ok := py.Int(raw)
	if text, isString := py.String(raw); isString {
		trimmed := py.Strip(text)
		ok = trimmed != "" && strings.Trim(trimmed, "0123456789") == ""
		if ok {
			parsed, err := strconv.ParseInt(trimmed, 10, 64)
			value, ok = parsed, err == nil
		}
	}
	if !ok {
		return 0, errs.Invalidf("%s must be an integer", key)
	}
	if value < minimum || value > maximum {
		return 0, errs.Invalidf("%s must be between %d and %d", key, minimum, maximum)
	}
	return value, nil
}

func pyStr(raw json.RawMessage) string {
	if text, ok := py.String(raw); ok {
		return text
	}
	if py.Kind(raw) == 0 {
		return "None"
	}
	return py.ReprJSON(raw)
}

func NormalizeBaseURL(raw json.RawMessage) (string, error) {
	value := ""
	if py.Truthy(raw) {
		value = pyStr(raw)
	}
	value = strings.TrimRight(py.Strip(value), "/")
	invalid := errs.Invalidf("subscription_base_url must be an http(s) URL without credentials, query or fragment")
	parsed, err := py.SplitURL(value)
	if err != nil {
		return "", errs.Invalid{Msg: err.Error()}
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.HasUserinfo() ||
		parsed.Query != "" || parsed.Fragment != "" || py.HasSpace(value) {
		return "", invalid
	}
	if _, _, err := parsed.Port(); err != nil {
		return "", errs.Invalidf("invalid subscription_base_url port")
	}
	return value, nil
}

func NormalizeContactEmail(raw json.RawMessage) (string, error) {
	invalid := errs.Invalidf("invalid contact_email")
	value, ok := py.String(raw)
	if !ok {
		return "", invalid
	}
	address := py.Strip(value)
	if address == "" {
		return "", nil
	}
	if py.Len(address) > 254 || !contactEmailPattern.MatchString(address) {
		return "", invalid
	}
	at := strings.LastIndexByte(address, '@')
	local, domain := address[:at], address[at+1:]
	if len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") ||
		strings.Contains(local, "..") || len(domain) > 253 {
		return "", invalid
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return "", invalid
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", invalid
		}
	}
	last := labels[len(labels)-1]
	if len(last) < 2 || strings.Trim(last, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
		return "", invalid
	}
	return address, nil
}

func validHost(value string) bool {
	return value != "" && !strings.Contains(value, "/") && !py.HasSpace(value) && py.Len(value) <= 253
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
