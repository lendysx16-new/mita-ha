package outbound

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"mita/helper/errs"
	"mita/helper/py"
)

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func nonemptySplit(value string) []string {
	result := []string{}
	for _, item := range strings.Split(value, ",") {
		if item != "" {
			result = append(result, item)
		}
	}
	return result
}

func linkTruthy(value string) bool {
	switch strings.ToLower(value) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func linkTLS(query map[string]string, defaultTLS bool) (configObject, error) {
	security, exists := query["security"]
	if !exists {
		security = "none"
		if defaultTLS {
			security = "tls"
		}
	}
	security = strings.ToLower(security)
	switch security {
	case "", "none":
		return nil, nil
	case "tls", "reality", "xtls":
	default:
		return nil, errs.Invalidf("unsupported link security %s", py.Repr(security))
	}
	tls := configObject{"enabled": true}
	if name := firstNonempty(query["sni"], query["peer"], query["servername"]); name != "" {
		tls["server_name"] = name
	}
	if linkTruthy(firstNonempty(query["allowInsecure"], query["insecure"], query["allow_insecure"])) {
		tls["insecure"] = true
	}
	if value := query["alpn"]; value != "" {
		tls["alpn"] = nonemptySplit(value)
	}
	if value := query["fp"]; value != "" {
		tls["utls"] = configObject{"enabled": true, "fingerprint": value}
	}
	if security == "reality" {
		if query["pbk"] == "" {
			return nil, errs.Invalidf("a REALITY link needs pbk (the public key)")
		}
		reality := configObject{"enabled": true, "public_key": query["pbk"]}
		if query["sid"] != "" {
			reality["short_id"] = query["sid"]
		}
		for _, key := range []string{"support-x25519mlkem768", "support_x25519mlkem768", "supportX25519MLKEM768"} {
			if value, ok := query[key]; ok {
				switch strings.ToLower(py.Strip(value)) {
				case "true", "1", "yes":
					reality["support_x25519mlkem768"] = true
				case "false", "0", "no":
					reality["support_x25519mlkem768"] = false
				default:
					return nil, errs.Invalidf("REALITY X25519MLKEM768 flag must be true or false")
				}
				break
			}
		}
		tls["reality"] = reality
		if _, ok := tls["utls"]; !ok {
			tls["utls"] = configObject{"enabled": true, "fingerprint": "chrome"}
		}
	}
	return tls, nil
}

var xhttpFields = map[string]string{
	"host":                 "host",
	"path":                 "path",
	"mode":                 "mode",
	"headers":              "headers",
	"noGRPCHeader":         "no_grpc_header",
	"noSSEHeader":          "no_sse_header",
	"xPaddingBytes":        "x_padding_bytes",
	"xPaddingObfsMode":     "x_padding_obfs_mode",
	"xPaddingKey":          "x_padding_key",
	"xPaddingHeader":       "x_padding_header",
	"xPaddingPlacement":    "x_padding_placement",
	"xPaddingMethod":       "x_padding_method",
	"uplinkHTTPMethod":     "uplink_http_method",
	"sessionPlacement":     "session_placement",
	"sessionKey":           "session_key",
	"seqPlacement":         "seq_placement",
	"seqKey":               "seq_key",
	"uplinkDataPlacement":  "uplink_data_placement",
	"uplinkDataKey":        "uplink_data_key",
	"uplinkChunkSize":      "uplink_chunk_size",
	"scMaxEachPostBytes":   "sc_max_each_post_bytes",
	"scMinPostsIntervalMs": "sc_min_posts_interval_ms",
	"scMaxBufferedPosts":   "sc_max_buffered_posts",
	"scStreamUpServerSecs": "sc_stream_up_server_secs",
	"sessionIDTable":       "session_id_table",
	"sessionIDLength":      "session_id_length",
	"session-table":        "session_id_table",
	"session-length":       "session_id_length",
}

var xmuxFields = map[string]string{
	"maxConcurrency":   "max_concurrency",
	"maxConnections":   "max_connections",
	"cMaxReuseTimes":   "c_max_reuse_times",
	"hMaxRequestTimes": "h_max_request_times",
	"hMaxReusableSecs": "h_max_reusable_secs",
	"hKeepAlivePeriod": "h_keep_alive_period",
}

func xhttpOptions(options *py.Object, fields map[string]string, label string) (configObject, error) {
	aliases := map[string]string{}
	for source, target := range fields {
		aliases[source], aliases[target], aliases[strings.ReplaceAll(target, "_", "-")] = target, target, target
	}
	result := configObject{}
	for _, key := range options.Keys() {
		target, ok := aliases[key]
		if !ok {
			return nil, errs.Invalidf("unsupported %s options; use native awgm-box JSON", label)
		}
		result[target] = options.Get(key)
	}
	return result, nil
}

func linkTransport(query map[string]string) (configObject, error) {
	kind := strings.ToLower(firstNonempty(query["type"], query["net"], "tcp"))
	host, path := query["host"], query["path"]
	switch kind {
	case "tcp", "raw", "":
		return nil, nil
	case "xhttp", "splithttp":
		options := py.NewObject()
		if query["extra"] != "" {
			var err error
			options, err = py.ParseObject(json.RawMessage(query["extra"]))
			if err != nil || options == nil {
				return nil, errs.Invalidf("XHTTP extra must be a JSON object")
			}
		}
		for _, key := range []string{"host", "path", "mode"} {
			if query[key] != "" {
				options.SetValue(key, query[key])
			}
		}
		xmux := options.Get("reuse-settings")
		if options.Has("xmux") {
			xmux = options.Get("xmux")
		}
		options.Delete("reuse-settings")
		options.Delete("xmux")
		result, err := xhttpOptions(options, xhttpFields, "XHTTP")
		if err != nil {
			return nil, err
		}
		result["type"] = "xhttp"
		if len(xmux) > 0 && string(xmux) != "null" {
			reuse, err := py.ParseObject(xmux)
			if err != nil || reuse == nil {
				return nil, errs.Invalidf("unsupported XHTTP reuse options; use native awgm-box JSON")
			}
			result["xmux"], err = xhttpOptions(reuse, xmuxFields, "XHTTP reuse")
			if err != nil {
				return nil, err
			}
		}
		return result, nil
	case "ws":
		result := configObject{"type": "ws"}
		if path != "" {
			result["path"] = path
		}
		if host != "" {
			result["headers"] = configObject{"Host": host}
		}
		return result, nil
	case "grpc":
		return configObject{"type": "grpc", "service_name": query["serviceName"]}, nil
	case "http", "h2", "httpupgrade":
		result := configObject{"type": "http"}
		if kind == "httpupgrade" {
			result["type"] = kind
		}
		if host != "" {
			if kind == "httpupgrade" {
				result["host"] = host
			} else {
				result["host"] = nonemptySplit(host)
			}
		}
		if path != "" {
			result["path"] = path
		}
		return result, nil
	default:
		return nil, errs.Invalidf("unsupported link transport %s", py.Repr(kind))
	}
}

func decodeLinkBase64(value string) (string, error) {
	value = strings.NewReplacer("-", "+", "_", "/").Replace(py.Strip(value))
	value = strings.Join(strings.Fields(value), "")
	value += strings.Repeat("=", (4-len(value)%4)%4)
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil || !utf8.Valid(decoded) {
		return "", errs.Invalidf("invalid base64 link")
	}
	return string(decoded), nil
}

func linkInteger(raw json.RawMessage) (int64, bool) {
	if value, ok := py.String(raw); ok {
		n, err := strconv.ParseInt(py.Strip(value), 10, 64)
		return n, err == nil
	}
	n, ok := py.Int(raw)
	if ok {
		return n, true
	}
	var value float64
	if json.Unmarshal(raw, &value) == nil && py.Kind(raw) != 'n' && py.Kind(raw) != 't' && py.Kind(raw) != 'f' && value >= -9e18 && value <= 9e18 {
		return int64(value), true
	}
	return 0, false
}

func vmessLink(value string) (configObject, string, error) {
	decoded, err := decodeLinkBase64(value)
	var data object
	if err != nil || json.Unmarshal([]byte(decoded), &data) != nil || data == nil {
		return nil, "", errs.Invalidf("the vmess link is not valid base64 JSON")
	}
	port, ok := linkInteger(data["port"])
	if !ok {
		return nil, "", errs.Invalidf("the vmess link has an invalid port")
	}
	aid := int64(0)
	if py.Truthy(data["aid"]) {
		var ok bool
		aid, ok = linkInteger(data["aid"])
		if !ok {
			return nil, "", errs.Invalidf("the vmess link has an invalid alter_id")
		}
	}
	out := configObject{"type": "vmess", "server": text(data["add"]), "server_port": port,
		"uuid": text(data["id"]), "security": firstNonempty(text(data["scy"]), "auto"), "alter_id": aid}
	query := map[string]string{"type": firstNonempty(text(data["net"]), "tcp"), "host": text(data["host"]),
		"path": text(data["path"]), "serviceName": text(data["path"]), "security": "none",
		"sni": text(data["sni"]), "alpn": text(data["alpn"]), "fp": text(data["fp"])}
	if text(data["tls"]) == "tls" {
		query["security"] = "tls"
	}
	if err := attachTransport(out, query, false); err != nil {
		return nil, "", err
	}
	return out, text(data["ps"]), nil
}

func attachTransport(out configObject, query map[string]string, defaultTLS bool) error {
	tls, err := linkTLS(query, defaultTLS)
	if err != nil {
		return err
	}
	if tls != nil {
		out["tls"] = tls
	}
	transport, err := linkTransport(query)
	if err != nil {
		return err
	}
	if transport != nil {
		out["transport"] = transport
	}
	return nil
}

func endpoint(u *url.URL) (string, int, error) {
	host := strings.ToLower(u.Hostname())
	if host == "" || u.Port() == "" || u.Port() == "0" {
		return "", 0, errs.Invalidf("the link needs a server and a port")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", 0, errs.Invalidf("the link has an invalid port")
	}
	return host, port, nil
}

func ParseShareLink(link string) (configObject, string, error) {
	link = py.Strip(link)
	scheme, rest, ok := strings.Cut(link, "://")
	if !ok {
		scheme = ""
	}
	scheme = strings.ToLower(scheme)
	if scheme == "vmess" {
		return vmessLink(rest)
	}
	const unsupported = "paste a vless://, vmess://, trojan://, ss://, hysteria2://, tuic://, socks5:// or http:// link, or sing-box JSON"
	switch scheme {
	case "ss", "hysteria2", "hy2", "vless", "trojan", "tuic", "socks", "socks5", "http", "https":
	default:
		return nil, "", errs.Invalidf("%s", unsupported)
	}
	if scheme == "ss" {
		authority := rest
		if i := strings.IndexAny(authority, "?#"); i >= 0 {
			authority = authority[:i]
		}
		if !strings.Contains(authority, "@") {
			decoded, err := decodeLinkBase64(authority)
			if err != nil {
				return nil, "", errs.Invalidf("the ss link is not valid")
			}
			rest = decoded + rest[len(authority):]
		}
	}
	u, err := url.Parse(scheme + "://" + rest)
	if err != nil {
		return nil, "", errs.Invalidf("the link has an invalid port")
	}
	query := map[string]string{}
	for key, values := range u.Query() {
		if len(values) > 0 {
			query[key] = values[len(values)-1]
		}
	}
	name, user, secret := u.Fragment, "", ""
	if u.User != nil {
		user = u.User.Username()
		secret, _ = u.User.Password()
	}
	host, port, err := endpoint(u)
	if err != nil {
		return nil, "", err
	}
	out := configObject{"type": scheme, "server": host, "server_port": port}
	switch scheme {
	case "ss":
		if secret == "" {
			decoded, err := decodeLinkBase64(user)
			if err != nil {
				return nil, "", errs.Invalidf("the ss link has invalid credentials")
			}
			user, secret, _ = strings.Cut(decoded, ":")
		}
		if query["plugin"] != "" {
			return nil, "", errs.Invalidf("Shadowsocks plugins are not supported")
		}
		out["type"], out["method"], out["password"] = "shadowsocks", user, secret
	case "hy2", "hysteria2":
		out["type"] = "hysteria2"
		out["password"] = user
		if secret != "" {
			out["password"] = user + ":" + secret
		}
		delete(query, "fp")
		query["security"] = "tls"
		out["tls"], err = linkTLS(query, true)
		if query["obfs"] != "" {
			if query["obfs"] != "salamander" {
				return nil, "", errs.Invalidf("only salamander obfuscation is supported")
			}
			out["obfs"] = configObject{"type": "salamander", "password": query["obfs-password"]}
		}
		for _, pair := range [][2]string{{"upmbps", "up_mbps"}, {"downmbps", "down_mbps"}} {
			value := query[pair[0]]
			if value != "" && strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
				if n, e := strconv.ParseInt(value, 10, 64); e == nil {
					out[pair[1]] = n
				}
			}
		}
	case "vless", "trojan":
		if scheme == "vless" {
			out["uuid"] = user
			if query["flow"] != "" {
				out["flow"] = query["flow"]
			}
			if query["encryption"] != "" && query["encryption"] != "none" {
				out["encryption"] = query["encryption"]
			}
		} else {
			out["password"] = user
		}
		err = attachTransport(out, query, scheme == "trojan")
	case "tuic":
		out["uuid"], out["password"] = user, secret
		query["security"] = "tls"
		out["tls"], err = linkTLS(query, true)
		for _, key := range []string{"congestion_control", "udp_relay_mode"} {
			if query[key] != "" {
				out[key] = query[key]
			}
		}
	case "socks", "socks5", "http", "https":
		if strings.HasPrefix(scheme, "socks") {
			out["type"], out["version"] = "socks", "5"
		} else {
			out["type"] = "http"
		}
		if user != "" {
			out["username"], out["password"] = user, secret
		}
		if scheme == "https" {
			out["tls"] = configObject{"enabled": true}
		}
	}
	if err != nil {
		return nil, "", err
	}
	return out, name, nil
}

func init() {
	Commands["outbound-share-link"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Link string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		out, name, err := ParseShareLink(req.Link)
		return configObject{"outbound": out, "name": name}, err
	}
}
