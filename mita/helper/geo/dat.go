package geo

import (
	"net/netip"
	"os"
	"strings"
	"syscall"
	"unicode/utf8"

	"mita/helper/errs"
	"mita/helper/py"
)

var errCorrupt = errs.Invalidf("corrupt .dat file")

type field struct {
	number, wire int
	value        uint64
	start, end   int
}

func varint(buf []byte, pos int) (uint64, int, error) {
	var result uint64
	for shift := 0; ; shift += 7 {
		if pos >= len(buf) || shift > 63 {
			return 0, 0, errCorrupt
		}
		b := buf[pos]
		pos++
		if shift == 63 && b > 1 {
			return 0, 0, errCorrupt
		}
		result |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return result, pos, nil
		}
	}
}

func fields(buf []byte, start, end int, yield func(field) (bool, error)) error {
	pos := start
	for pos < end {
		key, next, err := varint(buf, pos)
		if err != nil {
			return err
		}
		pos = next
		f := field{number: int(key >> 3), wire: int(key & 7)}
		switch f.wire {
		case 0:
			if f.value, pos, err = varint(buf, pos); err != nil {
				return err
			}
		case 2:
			length, next, err := varint(buf, pos)
			if err != nil {
				return err
			}
			if length > uint64(end) {
				return errCorrupt
			}
			f.start, f.end = next, next+int(length)
			pos = f.end
		case 1:
			pos += 8
		case 5:
			pos += 4
		default:
			return errCorrupt
		}
		if pos > end {
			return errCorrupt
		}
		stop, err := yield(f)
		if err != nil || stop {
			return err
		}
	}
	return nil
}

func text(buf []byte, f field) string {
	return strings.ToValidUTF8(string(buf[f.start:f.end]), string(utf8.RuneError))
}

func ReadDatCategory(path, kind, category string) (py.Value, error) {
	name, attribute, _ := strings.Cut(category, "@")
	file, err := os.Open(path)
	if err != nil {
		return nil, errs.Invalidf("could not read %s.dat", kind)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, errs.Invalidf("could not read %s.dat", kind)
	}
	if info.Size() == 0 {
		return nil, errs.Invalidf("%s.dat is empty", kind)
	}
	buf, err := syscall.Mmap(int(file.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, errs.Invalidf("could not read %s.dat", kind)
	}
	defer syscall.Munmap(buf)
	var result py.Value
	err = fields(buf, 0, len(buf), func(entry field) (bool, error) {
		if entry.number != 1 || entry.wire != 2 {
			return false, nil
		}
		code := ""
		err := fields(buf, entry.start, entry.end, func(f field) (bool, error) {
			if f.number == 1 && f.wire == 2 {
				code = text(buf, f)
				return true, nil
			}
			return false, nil
		})
		if err != nil {
			return false, err
		}
		if strings.ToLower(code) != name {
			return false, nil
		}
		if kind == "geosite" {
			result, err = datGeosite(buf, entry, attribute)
		} else {
			result, err = datGeoIP(buf, entry)
		}
		return true, err
	})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errs.Invalidf("no category %s in %s.dat", py.Repr(name), kind)
	}
	return result, nil
}

func datGeosite(buf []byte, entry field, attribute string) (py.Value, error) {
	keys := []string{"domain_keyword", "domain_regex", "domain_suffix", "domain"}
	values := map[string][]string{}
	seen := map[string]map[string]bool{}
	for _, key := range keys {
		seen[key] = map[string]bool{}
	}
	err := fields(buf, entry.start, entry.end, func(domain field) (bool, error) {
		if domain.number != 2 || domain.wire != 2 {
			return false, nil
		}
		kind, value, kindSeen := uint64(2), "", false
		attributes := map[string]bool{}
		err := fields(buf, domain.start, domain.end, func(f field) (bool, error) {
			switch {
			case f.number == 1 && f.wire == 0:
				kind, kindSeen = f.value, true
			case f.number == 2 && f.wire == 2:
				value = text(buf, f)
			case f.number == 3 && f.wire == 2:
				return false, fields(buf, f.start, f.end, func(a field) (bool, error) {
					if a.number == 1 && a.wire == 2 {
						attributes[text(buf, a)] = true
					}
					return false, nil
				})
			}
			return false, nil
		})
		if err != nil {
			return false, err
		}
		if !kindSeen {
			kind = 0
		}
		if (attribute != "" && !attributes[attribute]) || kind > 3 || value == "" {
			return false, nil
		}
		if kind == 2 || kind == 3 {
			value = strings.ToLower(value)
		}
		if key := keys[kind]; !seen[key][value] {
			seen[key][value] = true
			values[key] = append(values[key], value)
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	rule := &py.Dict{}
	for _, key := range keys {
		if len(values[key]) > 0 {
			rule.Set(key, values[key])
		}
	}
	if len(rule.Pairs) == 0 {
		return nil, errs.Invalidf("the category is empty")
	}
	return ruleSet(rule), nil
}

func datGeoIP(buf []byte, entry field) (py.Value, error) {
	ranges := []string{}
	seen := map[string]bool{}
	err := fields(buf, entry.start, entry.end, func(cidr field) (bool, error) {
		if cidr.number == 3 && cidr.wire == 0 && cidr.value != 0 {
			return false, errs.Invalidf("reverse-match GeoIP categories are not supported")
		}
		if cidr.number != 2 || cidr.wire != 2 {
			return false, nil
		}
		var address []byte
		var prefix uint64
		err := fields(buf, cidr.start, cidr.end, func(f field) (bool, error) {
			if f.number == 1 && f.wire == 2 {
				address = buf[f.start:f.end]
			} else if f.number == 2 && f.wire == 0 {
				prefix = f.value
			}
			return false, nil
		})
		if err != nil {
			return false, err
		}
		addr, ok := netip.AddrFromSlice(address)
		if !ok || prefix > uint64(addr.BitLen()) || prefix == 0 {
			return false, nil
		}
		network, err := addr.Prefix(int(prefix))
		if err != nil {
			return false, nil
		}
		if text := network.String(); !seen[text] {
			seen[text] = true
			ranges = append(ranges, text)
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if len(ranges) == 0 {
		return nil, errs.Invalidf("the category has no networks")
	}
	rule := &py.Dict{}
	rule.Set("ip_cidr", ranges)
	return ruleSet(rule), nil
}

func ruleSet(rule *py.Dict) py.Value {
	set := &py.Dict{}
	set.Set("version", 2)
	set.Set("rules", []py.Value{rule})
	return set
}
