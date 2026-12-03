package cli

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"google.golang.org/protobuf/proto"
)

func TestWriteConnectionIPs(t *testing.T) {
	session := func(user, state, addr string) *appctlpb.SessionInfo {
		return &appctlpb.SessionInfo{UserName: proto.String(user), State: proto.String(state), RemoteAddr: proto.String(addr)}
	}
	info := &appctlpb.SessionInfoList{Items: []*appctlpb.SessionInfo{
		session("alice", "ESTABLISHED", "192.0.2.1:1000"),
		session("alice", "ESTABLISHED", "[2001:db8::1]:2000"),
		session("bob", "ESTABLISHED", "198.51.100.1:3000"),
		session("bob", "CLOSED", "198.51.100.2:4000"),
		session("", "ESTABLISHED", "203.0.113.1:5000"),
	}}
	var out bytes.Buffer
	if err := writeConnectionIPs(info, &out); err != nil {
		t.Fatal(err)
	}
	var got map[string][]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"alice": {"192.0.2.1:1000", "[2001:db8::1]:2000"},
		"bob":   {"198.51.100.1:3000"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
