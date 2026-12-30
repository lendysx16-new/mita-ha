package adminapi

import (
	"encoding/json"
	"reflect"
	"testing"

	"mita/helper/py"
)

func TestDeviceClientIPs(t *testing.T) {
	var users []object
	if err := json.Unmarshal([]byte("[{\"username\":\"alice\",\"devices\":[{\"id\":\"one\",\"mita_username\":\"dev_a\",\"password\":\"secret-a\"},{\"id\":\"two\",\"mita_username\":\"dev_b\",\"password\":\"secret-b\"}]}]"), &users); err != nil {
		t.Fatal(err)
	}
	cfg := object{"hysteria2_enabled": py.Marshal(true)}
	user, err := PublicUser(users[0], cfg)
	if err != nil {
		t.Fatal(err)
	}
	projected := []object{user}
	s := Server{Clients: func() (map[string][]string, map[string]string) {
		return map[string][]string{"dev_a": {"192.0.2.1", "2001:db8::1"}, "dev_b": {"192.0.2.1"}}, map[string]string{"dev_b": "198.51.100.2"}
	}}
	s.addClientIPs(users, projected)
	var devices []struct {
		Mieru    []string `json:"mita_ips"`
		Hy2      string   `json:"hy2_last_ip"`
		Password string
	}
	if err := json.Unmarshal(projected[0]["devices"], &devices); err != nil {
		t.Fatal(err)
	}
	if len(devices) != 2 || !reflect.DeepEqual(devices[0].Mieru, []string{"192.0.2.1", "2001:db8::1"}) || !reflect.DeepEqual(devices[1].Mieru, []string{"192.0.2.1"}) || devices[0].Hy2 != "" || devices[1].Hy2 != "198.51.100.2" || devices[0].Password != "" || devices[1].Password != "" {
		t.Fatal("IP association or credential redaction failed")
	}
	s.Clients = nil
	s.addClientIPs(users, projected)
	if err := json.Unmarshal(projected[0]["devices"], &devices); err != nil || len(devices[0].Mieru) != 0 || len(devices[1].Mieru) != 0 {
		t.Fatal("offline Mieru retained stale live IPs")
	}
}
