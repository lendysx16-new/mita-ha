package clientip

import (
	"net/netip"
)

func ParseEndpoint(value string) string {
	if len(value) > 128 {
		return ""
	}
	endpoint, err := netip.ParseAddrPort(value)
	if err != nil || endpoint.Port() == 0 {
		return ""
	}
	addr := endpoint.Addr().WithZone("").Unmap()
	if addr.IsUnspecified() || addr.IsMulticast() {
		return ""
	}
	return addr.String()
}
