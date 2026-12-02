package py

import (
	"errors"
	"fmt"
	"math/bits"
	"net/netip"
	"strconv"
	"strings"
)

func IPAddress(s string) (string, error) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", fmt.Errorf("%s does not appear to be an IPv4 or IPv6 address", Repr(s))
	}
	return formatAddr(addr), nil
}

func IPNetwork(s string) (string, error) {
	invalid := fmt.Errorf("%s does not appear to be an IPv4 or IPv6 network", Repr(s))
	address, mask, found := strings.Cut(s, "/")
	if !found {
		mask = ""
	}
	addr, err := netip.ParseAddr(address)
	if err != nil || addr.Zone() != "" {
		return "", invalid
	}
	size := addr.BitLen()
	length := size
	if found {
		length, err = prefixLength(mask, addr.Is4())
		if err != nil || length > size {
			return "", invalid
		}
	}
	prefix, err := addr.Prefix(length)
	if err != nil {
		return "", invalid
	}
	return formatAddr(prefix.Addr()) + "/" + strconv.Itoa(length), nil
}

func prefixLength(mask string, ipv4 bool) (int, error) {
	if mask != "" && strings.Trim(mask, "0123456789") == "" {
		return strconv.Atoi(mask)
	}
	if !ipv4 {
		return 0, errors.New("invalid prefix")
	}
	netmask, err := netip.ParseAddr(mask)
	if err != nil || !netmask.Is4() {
		return 0, errors.New("invalid netmask")
	}
	b := netmask.As4()
	value := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	if ones := bits.LeadingZeros32(^value); value<<ones == 0 {
		return ones, nil
	}
	if zeros := bits.LeadingZeros32(value); ^value<<zeros == 0 {
		return zeros, nil
	}
	return 0, errors.New("invalid netmask")
}

func formatAddr(addr netip.Addr) string {
	return addr.String()
}
