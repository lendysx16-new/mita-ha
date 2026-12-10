package outbound

import (
	"net"
	"os"
	"runtime"
	"testing"
)

func TestListenerOwnership(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux container")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ports := map[int]bool{ln.Addr().(*net.TCPAddr).Port: true}
	if ok, err := processListeners(os.Getpid(), ports); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _ := processListeners(os.Getppid(), ports); ok {
		t.Fatal("accepted another process listener")
	}
}
func TestAWGAddressValidation(t *testing.T) {
	for _, s := range []string{"300.2.3.4/32", "2001:db8::/129", "bad", ""} {
		if _, err := awgAddresses(s, false); err == nil {
			t.Fatal(s)
		}
	}
	if _, err := awgAddresses("192.0.2.1/32,2001:db8::/64", false); err != nil {
		t.Fatal(err)
	}
}
