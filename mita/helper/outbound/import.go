package outbound

import (
	"encoding/json"
	"strconv"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

func asObject(raw json.RawMessage) object {
	var value object
	_ = json.Unmarshal(raw, &value)
	return value
}

func asList(raw json.RawMessage) []json.RawMessage {
	var value []json.RawMessage
	_ = json.Unmarshal(raw, &value)
	return value
}

func asText(raw json.RawMessage) string {
	switch string(raw) {
	case "true", "false":
		return string(raw)
	}
	return text(raw)
}

func pick(raw ...json.RawMessage) json.RawMessage {
	for _, value := range raw {
		if py.Truthy(value) {
			return value
		}
	}
	return nil
}

func putFields(dst configObject, src object, fields ...string) {
	for _, key := range fields {
		if raw, ok := src[key]; ok {
			dst[key] = raw
		}
	}
}

func csv(raw json.RawMessage) (string, error) {
	if !py.Truthy(raw) {
		return "", nil
	}
	if py.IsString(raw) {
		return text(raw), nil
	}
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		return "", errs.Invalidf("invalid ALPN options")
	}
	return strings.Join(values, ","), nil
}

func xhttpConfig(raw json.RawMessage) (configObject, error) {
	options := py.NewObject()
	if py.Truthy(raw) {
		var err error
		options, err = py.ParseObject(raw)
		if err != nil || options == nil {
			return nil, errs.Invalidf("XHTTP options must be an object")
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
}

func ClashOutbound(proxy object) (configObject, error) {
	protocol := text(proxy["type"])
	switch protocol {
	case "ss":
		protocol = "shadowsocks"
	case "socks5":
		protocol = "socks"
	}
	switch protocol {
	case "vless", "vmess", "trojan", "shadowsocks", "hysteria2", "tuic", "socks", "http", "mieru":
	default:
		return nil, errs.Invalidf("unsupported Clash proxy")
	}
	for _, key := range []string{"plugin", "dialer-proxy", "smux", "shadow-tls", "ech-opts"} {
		if py.Truthy(proxy[key]) {
			return nil, errs.Invalidf("unsupported Clash proxy options")
		}
	}
	port := proxy["port"]
	if value := text(port); len(value) > 0 && len(value) <= 5 && strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
		n, err := strconv.Atoi(value)
		if err == nil {
			port = py.Marshal(n)
		}
	}
	out := configObject{"type": protocol, "server": proxy["server"], "server_port": port}
	putFields(out, proxy, "uuid", "password", "username", "flow")
	switch protocol {
	case "mieru":
		putFields(out, proxy, "transport", "multiplexing")
		if value := proxy["port-range"]; py.Truthy(value) {
			if py.Kind(value) == '[' {
				out["server_ports"] = value
			} else {
				out["server_ports"] = []json.RawMessage{value}
			}
		}
		if value := proxy["traffic-pattern"]; py.Truthy(value) {
			out["traffic_pattern"] = value
		}
		if len(port) == 0 || string(port) == "null" {
			delete(out, "server_port")
		}
		return out, nil
	case "vmess":
		out["security"] = pick(proxy["cipher"], py.Marshal("auto"))
		out["alter_id"] = json.RawMessage("0")
		if v, ok := proxy["alterId"]; ok {
			out["alter_id"] = v
		}
	case "shadowsocks":
		out["method"] = proxy["cipher"]
	case "socks":
		out["version"] = "5"
	case "tuic":
		for source, dest := range map[string]string{"congestion-controller": "congestion_control", "udp-relay-mode": "udp_relay_mode"} {
			if value, ok := proxy[source]; ok {
				out[dest] = value
			}
		}
	}
	encryption := proxy["encryption"]
	if len(encryption) > 0 && string(encryption) != "null" && string(encryption) != "\"\"" && string(encryption) != "\"none\"" {
		if protocol != "vless" || !py.IsString(encryption) {
			return nil, errs.Invalidf("unsupported Clash encryption setting")
		}
		out["encryption"] = encryption
	}
	if py.Truthy(proxy["obfs"]) {
		if protocol != "hysteria2" || text(proxy["obfs"]) != "salamander" {
			return nil, errs.Invalidf("unsupported Clash obfuscation")
		}
		password, ok := proxy["obfs-password"]
		if !ok {
			password = py.Marshal("")
		}
		out["obfs"] = configObject{"type": "salamander", "password": password}
	}
	reality := asObject(proxy["reality-opts"])
	security := "none"
	if len(reality) > 0 {
		security = "reality"
	} else if py.Truthy(proxy["tls"]) || protocol == "trojan" || protocol == "hysteria2" || protocol == "tuic" {
		security = "tls"
	}
	alpn, err := csv(proxy["alpn"])
	if err != nil {
		return nil, err
	}
	query := map[string]string{
		"security": security, "sni": text(pick(proxy["servername"], proxy["sni"])),
		"allowInsecure": asText(proxy["skip-cert-verify"]), "alpn": alpn,
		"pbk": text(reality["public-key"]), "sid": text(reality["short-id"]),
	}
	if protocol != "hysteria2" {
		query["fp"] = text(proxy["client-fingerprint"])
	}
	if raw, ok := reality["support-x25519mlkem768"]; ok {
		query["support-x25519mlkem768"] = asText(raw)
	}
	tls, err := linkTLS(query, false)
	if err != nil {
		return nil, err
	}
	if tls != nil {
		out["tls"] = tls
	}
	network := firstNonempty(text(proxy["network"]), "tcp")
	if network == "xhttp" || network == "splithttp" {
		out["transport"], err = xhttpConfig(proxy["xhttp-opts"])
		return out, err
	}
	switch network {
	case "tcp", "ws", "grpc", "httpupgrade":
	default:
		return nil, errs.Invalidf("unsupported Clash transport")
	}
	ws, grpc, upgrade := asObject(proxy["ws-opts"]), asObject(proxy["grpc-opts"]), asObject(proxy["http-upgrade-opts"])
	path := text(upgrade["path"])
	if network == "ws" {
		path = text(ws["path"])
	}
	transport, err := linkTransport(map[string]string{
		"type": network, "path": path, "serviceName": text(grpc["grpc-service-name"]), "host": text(upgrade["host"]),
	})
	if err != nil {
		return nil, err
	}
	if transport != nil {
		if network == "ws" {
			for src, dst := range map[string]string{"headers": "headers", "max-early-data": "max_early_data", "early-data-header-name": "early_data_header_name"} {
				if value, ok := ws[src]; ok {
					transport[dst] = value
				}
			}
		}
		out["transport"] = transport
	}
	return out, nil
}

func xrayStream(out configObject, stream object, protocol string) error {
	security := firstNonempty(text(stream["security"]), "none")
	options := asObject(stream[security+"Settings"])
	for key, value := range options {
		if (strings.HasPrefix(key, "pinnedPeerCert") || key == "certificates") && py.Truthy(value) {
			return errs.Invalidf("unsupported Xray certificate options")
		}
	}
	alpn, err := csv(options["alpn"])
	if err != nil {
		return err
	}
	query := map[string]string{
		"security": security, "sni": text(options["serverName"]), "allowInsecure": asText(options["allowInsecure"]),
		"alpn": alpn, "pbk": text(pick(options["publicKey"], options["password"])), "sid": text(options["shortId"]),
	}
	if protocol != "hysteria2" {
		query["fp"] = text(options["fingerprint"])
	}
	tls, err := linkTLS(query, protocol == "hysteria2")
	if err != nil {
		return err
	}
	if tls != nil {
		out["tls"] = tls
	}
	network := firstNonempty(text(stream["network"]), "tcp")
	if network == "hysteria" && protocol == "hysteria2" {
		if tls == nil {
			return errs.Invalidf("Hysteria2 requires TLS")
		}
		return nil
	}
	if network == "raw" || network == "tcp" {
		options = asObject(pick(stream["rawSettings"], stream["tcpSettings"]))
		header := text(asObject(options["header"])["type"])
		if header != "" && header != "none" {
			return errs.Invalidf("unsupported Xray TCP header")
		}
		return nil
	}
	if network == "xhttp" || network == "splithttp" {
		options := py.NewObject()
		raw := pick(stream["xhttpSettings"], stream["splithttpSettings"])
		if len(raw) > 0 {
			parsed, err := py.ParseObject(raw)
			if err != nil || parsed == nil {
				return errs.Invalidf("XHTTP options must be an object")
			}
			if extra := parsed.Get("extra"); py.Truthy(extra) {
				options, err = py.ParseObject(extra)
				if err != nil || options == nil {
					return errs.Invalidf("XHTTP extra must be a JSON object")
				}
			}
			for _, key := range parsed.Keys() {
				if key != "extra" {
					options.Set(key, parsed.Get(key))
				}
			}
		}
		data, err := options.MarshalJSON()
		if err != nil {
			return err
		}
		out["transport"], err = xhttpConfig(data)
		return err
	}
	switch network {
	case "ws", "grpc", "httpupgrade":
	default:
		return errs.Invalidf("unsupported Xray transport")
	}
	options = asObject(stream[network+"Settings"])
	if network == "grpc" && (py.Truthy(options["multiMode"]) || py.Truthy(options["authority"])) {
		return errs.Invalidf("unsupported Xray gRPC multiMode or authority")
	}
	transport, err := linkTransport(map[string]string{
		"type": network, "serviceName": text(options["serviceName"]), "path": text(options["path"]), "host": text(options["host"]),
	})
	if err != nil {
		return err
	}
	if network == "ws" && py.Truthy(options["headers"]) {
		headers := configObject{}
		if original, ok := transport["headers"].(configObject); ok {
			for key, value := range original {
				headers[key] = value
			}
		}
		for key, value := range asObject(options["headers"]) {
			headers[key] = value
		}
		transport["headers"] = headers
	}
	out["transport"] = transport
	return nil
}

func XrayOutbounds(proxy object) ([]configObject, error) {
	protocol := text(proxy["protocol"])
	settings, stream := asObject(proxy["settings"]), asObject(proxy["streamSettings"])
	if py.Truthy(proxy["proxySettings"]) || py.Truthy(asObject(stream["sockopt"])["dialerProxy"]) {
		return nil, errs.Invalidf("chained Xray outbounds are unsupported")
	}
	mask := asObject(stream["finalmask"])
	udp := append(asList(mask["udp"]), asList(asObject(mask["quicParams"])["udp"])...)
	if py.Truthy(mask["tcp"]) || (len(udp) > 0 && protocol != "hysteria") {
		return nil, errs.Invalidf("unsupported Xray packet mask")
	}
	result := []configObject{}
	add := func(server object, out configObject, kind string) error {
		if len(result) >= 513 {
			return errs.Invalidf("subscription exceeds the limit of 512 servers or groups")
		}
		out["server"], out["server_port"] = server["address"], server["port"]
		if err := xrayStream(out, stream, kind); err != nil {
			return err
		}
		result = append(result, out)
		return nil
	}
	switch protocol {
	case "hysteria":
		hy := asObject(stream["hysteriaSettings"])
		version, ok := py.Int(pick(hy["version"], settings["version"]))
		if !ok || version != 2 {
			return nil, errs.Invalidf("unsupported Xray Hysteria version")
		}
		out := configObject{"type": "hysteria2", "password": hy["auth"]}
		if len(udp) > 0 {
			first := asObject(udp[0])
			if len(udp) != 1 || text(first["type"]) != "salamander" {
				return nil, errs.Invalidf("unsupported Xray Hysteria2 packet mask")
			}
			password := text(asObject(first["settings"])["password"])
			if password == "" {
				return nil, errs.Invalidf("Xray Salamander requires a password")
			}
			out["obfs"] = configObject{"type": "salamander", "password": password}
		}
		if err := add(settings, out, "hysteria2"); err != nil {
			return nil, err
		}
	case "vless", "vmess":
		for _, raw := range asList(settings["vnext"]) {
			server := asObject(raw)
			for _, raw := range asList(server["users"]) {
				user := asObject(raw)
				out := configObject{"type": protocol, "uuid": user["id"]}
				if protocol == "vless" {
					for _, key := range []string{"flow", "encryption"} {
						if py.Truthy(user[key]) && text(user[key]) != "none" {
							out[key] = user[key]
						}
					}
				} else {
					out["security"] = pick(user["security"], py.Marshal("auto"))
					out["alter_id"] = json.RawMessage("0")
					if value, ok := user["alterId"]; ok {
						out["alter_id"] = value
					}
				}
				if err := add(server, out, protocol); err != nil {
					return nil, err
				}
			}
		}
	case "trojan", "shadowsocks":
		for _, raw := range asList(settings["servers"]) {
			server := asObject(raw)
			out := configObject{"type": protocol, "password": server["password"]}
			if protocol == "shadowsocks" {
				out["method"] = server["method"]
			}
			if err := add(server, out, protocol); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errs.Invalidf("unsupported Xray outbound")
	}
	return result, nil
}

func validateLocalFiles(raw json.RawMessage) error {
	pending := []json.RawMessage{raw}
	for len(pending) > 0 {
		raw := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch py.Kind(raw) {
		case '{':
			for key, item := range asObject(raw) {
				if (strings.HasSuffix(key, "_path") || strings.HasSuffix(key, "_directory") || strings.HasSuffix(key, "_file")) && py.Truthy(item) {
					return errs.Invalidf("subscription outbounds cannot reference local files")
				}
				pending = append(pending, item)
			}
		case '[':
			pending = append(pending, asList(raw)...)
		}
	}
	return nil
}

func init() {
	Commands["subscription-clash-outbound"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Proxy object }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return ClashOutbound(req.Proxy)
	}
	Commands["subscription-xray-outbounds"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Proxy object }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return XrayOutbounds(req.Proxy)
	}
	Commands["subscription-validate-outbound"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Outbound json.RawMessage }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return nil, validateLocalFiles(req.Outbound)
	}
}
