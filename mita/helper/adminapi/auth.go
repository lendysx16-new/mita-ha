package adminapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const SessionSeconds int64 = 12 * 60 * 60

func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func Allowed(address string, allowed []string) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	for _, candidate := range allowed {
		if ip.Unmap().String() == candidate {
			return true
		}
	}
	return false
}

func Basic(header, username, password string) bool {
	scheme, encoded, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "basic") || strings.ContainsAny(encoded, "\r\n") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && Equal(string(decoded), username+":"+password)
}

func SessionToken(username, password string, expires int64) string {
	payload := fmt.Sprintf("v1.%d", expires)
	signature := hmac.New(sha256.New, []byte(password))
	_, _ = signature.Write([]byte(payload + ":" + username))
	return payload + "." + hex.EncodeToString(signature.Sum(nil))
}

var sessionPattern = regexp.MustCompile("^v1\\.([0-9]{10})\\.([0-9a-f]{64})$")

func ValidSession(cookie, username, password string, now int64) bool {
	value := ""
	for _, part := range strings.Split(cookie, ";") {
		if strings.HasPrefix(strings.TrimSpace(part), "mita_session=") {
			value = strings.TrimPrefix(strings.TrimSpace(part), "mita_session=")
			break
		}
	}
	match := sessionPattern.FindStringSubmatch(value)
	if match == nil {
		return false
	}
	expires, err := strconv.ParseInt(match[1], 10, 64)
	return err == nil && now < expires && expires-now <= SessionSeconds && Equal(value, SessionToken(username, password, expires))
}

type route struct {
	method string
	regex  *regexp.Regexp
	name   string
}

var routes = []route{
	{"GET", regexp.MustCompile(`^/?$`), "page"},
	{"GET", regexp.MustCompile(`^/assets/(?P<asset>(?:ui|traffic|users|user-detail|devices|outbounds|routing|router|shell|modal|components|confirm|settings|notifications)\.mjs|vendor/(?:preact|htm)\.mjs)$`), "asset"},
	{"GET", regexp.MustCompile(`^/api/state$`), "get_state"},
	{"GET", regexp.MustCompile(`^/api/traffic$`), "get_traffic"},
	{"GET", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/trafficpackage adminapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const SessionSeconds int64 = 12 * 60 * 60

func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func Allowed(address string, allowed []string) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	for _, candidate := range allowed {
		if ip.Unmap().String() == candidate {
			return true
		}
	}
	return false
}

func Basic(header, username, password string) bool {
	scheme, encoded, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "basic") || strings.ContainsAny(encoded, "\r\n") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && Equal(string(decoded), username+":"+password)
}

func SessionToken(username, password string, expires int64) string {
	payload := fmt.Sprintf("v1.%d", expires)
	signature := hmac.New(sha256.New, []byte(password))
	_, _ = signature.Write([]byte(payload + ":" + username))
	return payload + "." + hex.EncodeToString(signature.Sum(nil))
}

var sessionPattern = regexp.MustCompile("^v1\\.([0-9]{10})\\.([0-9a-f]{64})$")

func ValidSession(cookie, username, password string, now int64) bool {
	value := ""
	for _, part := range strings.Split(cookie, ";") {
		if strings.HasPrefix(strings.TrimSpace(part), "mita_session=") {
			value = strings.TrimPrefix(strings.TrimSpace(part), "mita_session=")
			break
		}
	}
	match := sessionPattern.FindStringSubmatch(value)
	if match == nil {
		return false
	}
	expires, err := strconv.ParseInt(match[1], 10, 64)
	return err == nil && now < expires && expires-now <= SessionSeconds && Equal(value, SessionToken(username, password, expires))
}

type route struct {
	method string
	regex  *regexp.Regexp
	name   string
}

var routes = []route{
	{"GET", regexp.MustCompile(`^/?$`), "page"},
	{"GET", regexp.MustCompile(`^/assets/(?P<asset>(?:ui|traffic|users|user-detail|devices|outbounds|routing|router|shell|modal|components|confirm|settings|notifications)\.mjs|vendor/(?:preact|htm)\.mjs)$`), "asset"},
	{"GET", regexp.MustCompile(`^/api/state$`), "get_state"},
	{"GET", regexp.MustCompile(`^/api/traffic$`), "get_traffic"},
), "get_user_traffic"},
	{"GET", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/domainspackage adminapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const SessionSeconds int64 = 12 * 60 * 60

func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func Allowed(address string, allowed []string) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	for _, candidate := range allowed {
		if ip.Unmap().String() == candidate {
			return true
		}
	}
	return false
}

func Basic(header, username, password string) bool {
	scheme, encoded, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "basic") || strings.ContainsAny(encoded, "\r\n") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && Equal(string(decoded), username+":"+password)
}

func SessionToken(username, password string, expires int64) string {
	payload := fmt.Sprintf("v1.%d", expires)
	signature := hmac.New(sha256.New, []byte(password))
	_, _ = signature.Write([]byte(payload + ":" + username))
	return payload + "." + hex.EncodeToString(signature.Sum(nil))
}

var sessionPattern = regexp.MustCompile("^v1\\.([0-9]{10})\\.([0-9a-f]{64})$")

func ValidSession(cookie, username, password string, now int64) bool {
	value := ""
	for _, part := range strings.Split(cookie, ";") {
		if strings.HasPrefix(strings.TrimSpace(part), "mita_session=") {
			value = strings.TrimPrefix(strings.TrimSpace(part), "mita_session=")
			break
		}
	}
	match := sessionPattern.FindStringSubmatch(value)
	if match == nil {
		return false
	}
	expires, err := strconv.ParseInt(match[1], 10, 64)
	return err == nil && now < expires && expires-now <= SessionSeconds && Equal(value, SessionToken(username, password, expires))
}

type route struct {
	method string
	regex  *regexp.Regexp
	name   string
}

var routes = []route{
	{"GET", regexp.MustCompile(`^/?$`), "page"},
	{"GET", regexp.MustCompile(`^/assets/(?P<asset>(?:ui|traffic|users|user-detail|devices|outbounds|routing|router|shell|modal|components|confirm|settings|notifications)\.mjs|vendor/(?:preact|htm)\.mjs)$`), "asset"},
	{"GET", regexp.MustCompile(`^/api/state$`), "get_state"},
	{"GET", regexp.MustCompile(`^/api/traffic$`), "get_traffic"},
), "get_user_domains"},
	{"GET", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/devices/(?P<device_id>[A-Fa-f0-9]{16})/domainspackage adminapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const SessionSeconds int64 = 12 * 60 * 60

func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func Allowed(address string, allowed []string) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	for _, candidate := range allowed {
		if ip.Unmap().String() == candidate {
			return true
		}
	}
	return false
}

func Basic(header, username, password string) bool {
	scheme, encoded, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "basic") || strings.ContainsAny(encoded, "\r\n") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && Equal(string(decoded), username+":"+password)
}

func SessionToken(username, password string, expires int64) string {
	payload := fmt.Sprintf("v1.%d", expires)
	signature := hmac.New(sha256.New, []byte(password))
	_, _ = signature.Write([]byte(payload + ":" + username))
	return payload + "." + hex.EncodeToString(signature.Sum(nil))
}

var sessionPattern = regexp.MustCompile("^v1\\.([0-9]{10})\\.([0-9a-f]{64})$")

func ValidSession(cookie, username, password string, now int64) bool {
	value := ""
	for _, part := range strings.Split(cookie, ";") {
		if strings.HasPrefix(strings.TrimSpace(part), "mita_session=") {
			value = strings.TrimPrefix(strings.TrimSpace(part), "mita_session=")
			break
		}
	}
	match := sessionPattern.FindStringSubmatch(value)
	if match == nil {
		return false
	}
	expires, err := strconv.ParseInt(match[1], 10, 64)
	return err == nil && now < expires && expires-now <= SessionSeconds && Equal(value, SessionToken(username, password, expires))
}

type route struct {
	method string
	regex  *regexp.Regexp
	name   string
}

var routes = []route{
	{"GET", regexp.MustCompile(`^/?$`), "page"},
	{"GET", regexp.MustCompile(`^/assets/(?P<asset>(?:ui|traffic|users|user-detail|devices|outbounds|routing|router|shell|modal|components|confirm|settings|notifications)\.mjs|vendor/(?:preact|htm)\.mjs)$`), "asset"},
	{"GET", regexp.MustCompile(`^/api/state$`), "get_state"},
	{"GET", regexp.MustCompile(`^/api/traffic$`), "get_traffic"},
), "get_device_domains"},
	{"GET", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/devices/(?P<device_id>[A-Fa-f0-9]{16})/traffic$`), "get_device_traffic"},
	{"GET", regexp.MustCompile(`^/api/log-db-status$`), "get_log_db"},
	{"GET", regexp.MustCompile(`^/api/backup-status$`), "get_backup"},
	{"POST", regexp.MustCompile(`^/api/users$`), "create_user"},
	{"POST", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/rotate-token$`), "rotate_token"},
	{"POST", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/password$`), "reset_password"},
	{"PATCH", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)$`), "update_user"},
	{"PUT", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/device-settings$`), "update_user"},
	{"PUT", regexp.MustCompile(`^/api/settings$`), "update_settings"},
	{"GET", regexp.MustCompile(`^/api/notifications$`), "get_notifications"},
	{"PUT", regexp.MustCompile(`^/api/notifications$`), "update_notifications"},
	{"POST", regexp.MustCompile(`^/api/notifications/test$`), "test_notification"},
	{"GET", regexp.MustCompile(`^/api/notifications/smtp$`), "get_smtp_notifications"},
	{"PUT", regexp.MustCompile(`^/api/notifications/smtp$`), "update_smtp_notifications"},
	{"POST", regexp.MustCompile(`^/api/notifications/smtp/test$`), "test_smtp_notification"},
	{"POST", regexp.MustCompile(`^/api/outbounds$`), "add_outbound"},
	{"POST", regexp.MustCompile(`^/api/outbound-subscription$`), "outbound_subscription"},
	{"POST", regexp.MustCompile(`^/api/outbound-candidate/test$`), "test_outbound_candidate"},
	{"POST", regexp.MustCompile(`^/api/outbounds/(?P<name>[^/]+)/subscription$`), "outbound_subscription"},
	{"POST", regexp.MustCompile(`^/api/outbounds/(?P<name>[^/]+)/subscription/source$`), "outbound_subscription_source"},
	{"POST", regexp.MustCompile(`^/api/mita/restart$`), "restart_mita"},
	{"PUT", regexp.MustCompile(`^/api/outbounds/(?P<name>[^/]+)$`), "update_outbound"},
	{"POST", regexp.MustCompile(`^/api/outbounds/(?P<name>[^/]+)/test$`), "test_outbound"},
	{"DELETE", regexp.MustCompile(`^/api/outbounds/(?P<name>[^/]+)$`), "delete_outbound"},
	{"DELETE", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)/devices/(?P<device_id>[A-Fa-f0-9]{16})$`), "delete_device"},
	{"DELETE", regexp.MustCompile(`^/api/users/(?P<username>[^/]+)$`), "delete_user"},
}

type Match struct {
	Name   string            `json:"name"`
	Params map[string]string `json:"params"`
	Allow  []string          `json:"allow"`
}

func Classify(method, path string) Match {
	result := Match{Params: map[string]string{}, Allow: []string{}}
	allowed := map[string]bool{}
	for _, entry := range routes {
		match := entry.regex.FindStringSubmatch(path)
		if match == nil {
			continue
		}
		allowed[entry.method] = true
		if entry.method == method && result.Name == "" {
			result.Name = entry.name
			for i, name := range entry.regex.SubexpNames() {
				if i > 0 && name != "" {
					result.Params[name] = match[i]
				}
			}
		}
	}
	for name := range allowed {
		result.Allow = append(result.Allow, name)
	}
	sort.Strings(result.Allow)
	return result
}

type authRequest struct {
	Username      string
	Password      string
	Authorization string
	Cookie        string
	Candidate     string
	Login         string
	Expires       int64
	Address       string
	Allowed       []string
	Method        string
	Path          string
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"admin-allowed":       authCommand(func(req authRequest) any { return Allowed(req.Address, req.Allowed) }),
	"admin-basic":         authCommand(func(req authRequest) any { return Basic(req.Authorization, req.Username, req.Password) }),
	"admin-session-token": authCommand(func(req authRequest) any { return SessionToken(req.Username, req.Password, req.Expires) }),
	"admin-session-valid": authCommand(func(req authRequest) any {
		return ValidSession(req.Cookie, req.Username, req.Password, time.Now().Unix())
	}),
	"admin-login": authCommand(func(req authRequest) any { return Equal(req.Login, req.Username) && Equal(req.Candidate, req.Password) }),
	"admin-route": authCommand(func(req authRequest) any { return Classify(req.Method, req.Path) }),

	"admin-authenticated": authCommand(func(req authRequest) any {
		return Basic(req.Authorization, req.Username, req.Password) || ValidSession(req.Cookie, req.Username, req.Password, time.Now().Unix())
	}),
}

func authCommand(fn func(authRequest) any) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		var req authRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return fn(req), nil
	}
}
