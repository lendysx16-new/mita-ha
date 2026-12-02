package mieru

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestPorts(t *testing.T) {
	ports, err := Ports("2022, 443, 2022")
	if err != nil || !reflect.DeepEqual(ports, []int{2022, 443}) {
		t.Fatal("incorrect port ordering or deduplication")
	}
	for _, value := range []string{"", "0", "65536", "2022,", "+80", "abc"} {
		if _, err := Ports(value); err == nil {
			t.Fatalf("invalid port accepted: %q", value)
		}
	}
}

func TestMigrationAndConfig(t *testing.T) {
	var users []object
	if err := json.Unmarshal([]byte("[{\"username\":\"alice\",\"password\":\"legacy\",\"allow_private_ip\":true,\"allow_loopback_ip\":true,\"legacy_enabled\":false,\"proxy_outbound\":\"old\",\"devices\":[{\"mita_username\":\"dev_a\",\"password\":\"device\",\"last_seen\":\"old\",\"extra\":7}]}]"), &users); err != nil {
		t.Fatal(err)
	}
	users, changed, err := MigrateUsers(users, "now")
	if err != nil || !changed || len(users[0]["proxy_outbound"]) != 0 {
		t.Fatal("legacy user migration failed")
	}
	var devices []object
	if err := json.Unmarshal(users[0]["devices"], &devices); err != nil || string(devices[0]["first_seen"]) != "\"old\"" || string(devices[0]["extra"]) != "7" {
		t.Fatal("device history or unknown field was lost")
	}
	if _, changed, err := MigrateUsers(users, "later"); err != nil || changed {
		t.Fatal("migration is not idempotent")
	}
	config, err := BuildConfig(users, object{"prefer_ipv4": json.RawMessage("false")}, []int{2022}, nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := config["users"].([]map[string]any)
	if len(accounts) != 1 || accounts[0]["name"] != "dev_a" || accounts[0]["allowPrivateIP"] != true || accounts[0]["allowLoopbackIP"] != false {
		t.Fatal("Mieru access policy changed")
	}
	if config["dns"].(map[string]string)["dualStack"] != "USE_FIRST_IP" {
		t.Fatal("DNS policy changed")
	}
}

func TestStatePath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "runtime", "state")
	if err := prepareState(root, path); err != nil {
		t.Fatal(err)
	}
	if err := prepareState(root, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "existing"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareState(root, path); err == nil {
		t.Fatal("nonempty directory was accepted")
	}
}

func TestAppliedFingerprint(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "mita-server.json"), []byte("{\"egress\":{}}"), 0600); err != nil {
		t.Fatal(err)
	}
	s := Supervisor{Root: root}
	if err := s.recordApplied(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "mita-applied-outbounds.json"))
	var value struct {
		Egress string
		Router bool
	}
	if err != nil || json.Unmarshal(raw, &value) != nil || value.Router || value.Egress != "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a" {
		t.Fatal("applied config fingerprint changed")
	}
}

func TestSupervisorControl(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "fake-mita")
	script := "#!/bin/sh\npid=\"$MITA_UDS_PATH.pid\"\ncase \"$1\" in\nrun) trap 'rm -f \"$pid\"; exit 0' TERM INT; echo $$ > \"$pid\"; while :; do sleep 0.1; done;;\nget) test -s \"$pid\";;\nstop) kill -TERM \"$(cat \"$pid\")\";;\n*) exit 1;;\nesac\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "mita-server.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := Supervisor{Root: root, Binary: path}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, filepath.Join(root, "runtime", "state")) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(15 * time.Second):
			t.Error("supervisor did not shut down")
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "mita-applied-outbounds.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	pidPath := filepath.Join(root, "mita.sock.pid")
	before, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	request := func(command string) bool {
		t.Helper()
		conn, err := net.DialTimeout("unix", filepath.Join(root, "mita-control.sock"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := conn.Write([]byte(command + "\n")); err != nil {
			t.Fatal(err)
		}
		var reply struct{ OK bool }
		if err := json.NewDecoder(conn).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return reply.OK
	}
	if request("invalid") || !request("restart") {
		t.Fatal("control protocol changed")
	}
	after, err := os.ReadFile(pidPath)
	if err != nil || string(before) == string(after) {
		t.Fatal("restart did not replace the child")
	}
}
