package publicapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHWIDPlan(t *testing.T) {
	var req HWIDRequest
	if err := json.Unmarshal([]byte(`{"token":"token","users":[{"token":"token","legacy_enabled":false,"device_limit":1,"devices":[]}],"headers":{"x-hwid":"phone123456","x-device-model":"Phone"}}`), &req); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	plan, err := PlanHWID(req, now)
	if err != nil || plan.Kind != "new" || len(plan.Device["id"]) != 16 || len(plan.Device["password"]) != 32 || !strings.HasPrefix(plan.Device["mita_username"], "dev_") {
		t.Fatalf("new device: %+v %v", plan, err)
	}
	if plan.Device["model"] != "Phone" || plan.Device["first_seen"] != "1970-01-01T00:01:40.000000Z" {
		t.Fatal("metadata or timestamp changed")
	}
	if err := json.Unmarshal([]byte(`[{"HWID":"phone123456"}]`), &req.Users[0].Devices); err != nil {
		t.Fatal(err)
	}
	plan, err = PlanHWID(req, now)
	if err != nil || plan.Kind != "existing" || plan.DeviceIndex != 0 {
		t.Fatalf("existing device: %+v %v", plan, err)
	}
	req.Headers["x-hwid"] = "other123456"
	plan, _ = PlanHWID(req, now)
	if plan.Kind != "limit" {
		t.Fatal("device limit bypassed")
	}
	req.Headers["x-hwid"] = "bad"
	plan, _ = PlanHWID(req, now)
	if plan.Kind != "required" {
		t.Fatal("legacy-disabled user got access")
	}
	req.Token = "wrong"
	plan, _ = PlanHWID(req, now)
	if plan.Kind != "not-found" {
		t.Fatal("invalid token accepted")
	}
}
