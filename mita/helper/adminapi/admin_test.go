package adminapi

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func TestAuth(t *testing.T) {
	password := "test-admin-password-long-enough"
	header := "Basic " + base64.StdEncoding.EncodeToString([]byte("operator:"+password))
	if !Basic(header, "operator", password) || Basic(header, "admin", password) {
		t.Fatal("Basic auth username not enforced")
	}
	now := int64(1800000000)
	token := SessionToken("operator", password, now+SessionSeconds)
	cookie := "other=x; mita_session=" + token
	if !ValidSession(cookie, "operator", password, now) || ValidSession(cookie, "admin", password, now) ||
		ValidSession(cookie, "operator", password, now+SessionSeconds) ||
		ValidSession("mita_session="+token+"x", "operator", password, now) {
		t.Fatal("invalid session accepted or valid session rejected")
	}
	if !Allowed("::ffff:127.0.0.1", []string{"127.0.0.1", "::1"}) || Allowed("127.0.0.2", []string{"127.0.0.1"}) {
		t.Fatal("admin source allowlist changed")
	}
}

func TestAdminRoutes(t *testing.T) {
	match := Classify("GET", "/api/users/alice/devices/0123456789abcdef/traffic")
	if match.Name != "get_device_traffic" || match.Params["username"] != "alice" || match.Params["device_id"] != "0123456789abcdef" {
		t.Fatalf("bad route: %+v", match)
	}
	match = Classify("PATCH", "/api/settings")
	if match.Name != "" || len(match.Allow) != 1 || match.Allow[0] != "PUT" {
		t.Fatalf("bad method match: %+v", match)
	}
	if Classify("GET", "/assets/admin-state.mjs").Name != "asset" ||
		Classify("GET", "/assets/vendor/hooks.mjs").Name != "asset" ||
		Classify("GET", "/assets/vendor/query.mjs").Name != "asset" ||
		Classify("GET", "/assets/vendor/preact.mjs").Name != "asset" ||
		Classify("GET", "/assets/../../admin.html").Name != "" {
		t.Fatal("asset allowlist changed")
	}
}

func TestUserPlans(t *testing.T) {
	var body object
	if err := json.Unmarshal([]byte(`{"username":" alice ","password":"secret","allow_private_ip":true}`), &body); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanUser(UserRequest{Action: "create", Body: body})
	if err != nil || !plan.Reload || plan.Fields["username"] != "alice" || plan.Fields["password"] != "secret" || plan.Fields["allow_private_ip"] != true {
		t.Fatalf("create: %+v %v", plan, err)
	}
	if _, err := PlanUser(UserRequest{Action: "create", Body: body, Names: []string{"alice"}}); err == nil {
		t.Fatal("duplicate account allowed")
	}
	if _, err := PlanUser(UserRequest{Action: "update", Body: object{"allow_private_ip": json.RawMessage(`"false"`)}}); err == nil {
		t.Fatal("string permission accepted")
	}
	if _, err := PlanUser(UserRequest{Action: "update", DeviceIDs: []string{"a", "b"}, Body: object{"device_limit": json.RawMessage("1")}}); err == nil {
		t.Fatal("lowered limit accepted")
	}
	if _, err := PlanUser(UserRequest{Action: "delete-device", DeviceIDs: []string{"a"}, DeviceID: "a"}); err == nil {
		t.Fatal("last device deleted without legacy access")
	}
	if _, err := PlanUser(UserRequest{Action: "delete-user", Names: []string{"alice"}}); err == nil {
		t.Fatal("last account deleted")
	}
	plan, err = PlanUser(UserRequest{Action: "password"})
	if err != nil || plan.Reload || len(plan.Generated) != 32 || plan.Fields["password"] != plan.Generated {
		t.Fatalf("generated password: %+v %v", plan, err)
	}
}
