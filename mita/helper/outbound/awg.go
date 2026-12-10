package outbound

import (
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"mita/helper/errs"
	"mita/helper/py"
)

var awgRange = regexp.MustCompile(`^\d+(-\d+)?$`)

var awgIgnored = map[string]bool{
	"dns": true, "fwmark": true, "table": true, "saveconfig": true,
	"preup": true, "postup": true, "predown": true, "postdown": true, "advancedsecurity": true,
}

var awgInts = map[string]string{
	"jc": "jc", "jmin": "jmin", "jmax": "jmax", "s1": "s1", "s2": "s2", "s3": "s3", "s4": "s4",
}

var awgStrings = map[string]string{
	"h1": "h1", "h2": "h2", "h3": "h3", "h4": "h4",
	"i1": "i1", "i2": "i2", "i3": "i3", "i4": "i4", "i5": "i5",
	"privatekey": "private_key", "headerprotectionkey": "header_protection_key",
}

var awgRanges = map[string]string{
	"contentpaddingaddition": "content_padding_addition", "rekeyaftertime": "rekey_after_time",
	"rekeytimeout": "rekey_timeout", "rejectaftertime": "reject_after_time",
	"keepalivetimeout": "keepalive_timeout", "maxhandshakeattempts": "max_handshake_attempts",
}

func IsAWGConfig(value string) bool {
	return strings.HasPrefix(value, "[") && strings.Contains(strings.ToLower(value), "[interface]")
}

func awgList(value string) []string {
	items := []string{}
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

func awgAddresses(value string, bare bool) ([]string, error) {
	values := awgList(value)
	if len(values) == 0 {
		return nil, errs.Invalidf("empty AmneziaWG address list")
	}
	for _, v := range values {
		if _, err := netip.ParsePrefix(v); err == nil {
			continue
		}
		if ip, err := netip.ParseAddr(v); bare && err == nil && ip.Zone() == "" {
			continue
		}
		return nil, errs.Invalidf("invalid AmneziaWG network address")
	}
	return values, nil
}
func awgBool(key, value string) (bool, error) {
	switch strings.ToLower(value) {
	case "true", "on", "yes", "1":
		return true, nil
	case "false", "off", "no", "0":
		return false, nil
	}
	return false, errs.Invalidf("AmneziaWG %s must be true or false", key)
}

func awgUint(key, value string, limit uint64) (uint64, error) {
	number, err := strconv.ParseUint(value, 10, 64)
	if err != nil || number > limit {
		return 0, errs.Invalidf("AmneziaWG %s must be a number up to %d", key, limit)
	}
	return number, nil
}

func ParseAWGConfig(config string) (object, string, error) {
	out := object{"type": py.Marshal("awg"), "useIntegratedTun": py.Marshal(false)}
	peers := []object{}
	section := ""
	seenInterface := false
	for _, line := range strings.Split(config, "\n") {
		if index := strings.IndexAny(line, "#;"); index >= 0 {
			line = line[:index]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			switch section {
			case "interface":
				if seenInterface {
					return nil, "", errs.Invalidf("AmneziaWG config has more than one [Interface] section")
				}
				seenInterface = true
			case "peer":
				peers = append(peers, object{})
			default:
				return nil, "", errs.Invalidf("unknown AmneziaWG config section [%s]", line[1:len(line)-1])
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, "", errs.Invalidf("AmneziaWG config line is not key = value: %s", displayName(line, 64))
		}
		name := strings.TrimSpace(key)
		key, value = strings.ToLower(name), strings.TrimSpace(value)
		if awgIgnored[key] {
			continue
		}
		switch section {
		case "interface":
			if err := awgInterface(out, name, key, value); err != nil {
				return nil, "", err
			}
		case "peer":
			if err := awgPeer(peers[len(peers)-1], name, key, value); err != nil {
				return nil, "", err
			}
		default:
			return nil, "", errs.Invalidf("AmneziaWG config must start with [Interface]")
		}
	}
	if !seenInterface {
		return nil, "", errs.Invalidf("AmneziaWG config has no [Interface] section")
	}
	if len(peers) == 0 {
		return nil, "", errs.Invalidf("AmneziaWG config has no [Peer] section")
	}
	out["peers"] = py.Marshal(peers)
	return out, text(peers[0]["address"]), nil
}

func awgInterface(out object, name, key, value string) error {
	if field, ok := awgStrings[key]; ok {
		out[field] = py.Marshal(value)
		return nil
	}
	if field, ok := awgRanges[key]; ok {
		if !awgRange.MatchString(value) {
			return errs.Invalidf("AmneziaWG %s must be a number or a min-max range", name)
		}
		out[field] = py.Marshal(value)
		return nil
	}
	if field, ok := awgInts[key]; ok {
		number, err := awgUint(name, value, 65535)
		if err != nil {
			return err
		}
		out[field] = py.Marshal(number)
		return nil
	}
	switch key {
	case "address":
		addresses, err := awgAddresses(value, true)
		if err != nil {
			return err
		}
		out["address"] = py.Marshal(addresses)
	case "mtu":
		number, err := awgUint(name, value, 65535)
		if err != nil {
			return err
		}
		out["mtu"] = py.Marshal(number)
	case "listenport":
		number, err := awgUint(name, value, 65535)
		if err != nil {
			return err
		}
		out["listen_port"] = py.Marshal(number)
	case "randomtrailers", "disablecookies":
		flag, err := awgBool(name, value)
		if err != nil {
			return err
		}
		if flag {
			out[map[string]string{"randomtrailers": "random_trailers", "disablecookies": "disable_cookies"}[key]] = py.Marshal(true)
		}
	default:
		return errs.Invalidf("unsupported AmneziaWG [Interface] key %s", displayName(name, 64))
	}
	return nil
}

func awgPeer(peer object, name, key, value string) error {
	switch key {
	case "endpoint":
		host, port, err := net.SplitHostPort(value)
		number, perr := strconv.ParseUint(port, 10, 16)
		if err != nil || host == "" || perr != nil || number == 0 {
			return errs.Invalidf("AmneziaWG Endpoint must be host:port")
		}
		peer["address"], peer["port"] = py.Marshal(host), py.Marshal(number)
	case "publickey":
		peer["public_key"] = py.Marshal(value)
	case "presharedkey":
		peer["preshared_key"] = py.Marshal(value)
	case "allowedips":
		addresses, err := awgAddresses(value, false)
		if err != nil {
			return err
		}
		peer["allowed_ips"] = py.Marshal(addresses)
	case "persistentkeepalive":
		if strings.EqualFold(value, "off") || value == "0" {
			return nil
		}
		if !awgRange.MatchString(value) {
			return errs.Invalidf("AmneziaWG PersistentKeepalive must be a number or a min-max range")
		}
		if strings.Contains(value, "-") {
			peer["persistent_keepalive_interval"] = py.Marshal(value)
		} else {
			number, err := awgUint(name, value, 65535)
			if err != nil {
				return err
			}
			peer["persistent_keepalive_interval"] = py.Marshal(number)
		}
	default:
		return errs.Invalidf("unsupported AmneziaWG [Peer] key %s", displayName(name, 64))
	}
	return nil
}
