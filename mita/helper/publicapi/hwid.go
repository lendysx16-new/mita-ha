package publicapi

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

var hwidPattern = regexp.MustCompile("^[A-Za-z0-9=-]{10,64}$")

type HWIDUser struct {
	Token         string
	LegacyEnabled *bool `json:"legacy_enabled"`
	DeviceLimit   int   `json:"device_limit"`
	Devices       []struct{ HWID string }
}

type HWIDRequest struct {
	Token   string
	Headers map[string]string
	Users   []HWIDUser
}

type HWIDPlan struct {
	Kind        string            `json:"kind"`
	UserIndex   int               `json:"user_index"`
	DeviceIndex int               `json:"device_index"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Device      map[string]string `json:"device,omitempty"`
	LastSeen    string            `json:"last_seen,omitempty"`
}

func header(headers map[string]string, name string, maxLen int) string {
	value := []rune(strings.TrimSpace(headers[name]))
	if len(value) > maxLen {
		value = value[:maxLen]
	}
	return string(value)
}

func randomBytes(n int) ([]byte, error) {
	data := make([]byte, n)
	_, err := rand.Read(data)
	return data, err
}

// PlanHWID is pure with respect to persisted state. The caller must hold the
// transaction lock until the plan is applied and Mieru accepts the new config.
func PlanHWID(req HWIDRequest, now time.Time) (HWIDPlan, error) {
	plan := HWIDPlan{Kind: "not-found", UserIndex: -1, DeviceIndex: -1}
	for i, user := range req.Users {
		if subtle.ConstantTimeCompare([]byte(user.Token), []byte(req.Token)) == 1 {
			plan.UserIndex = i
			break
		}
	}
	if plan.UserIndex < 0 {
		return plan, nil
	}
	user := req.Users[plan.UserIndex]
	hwid := header(req.Headers, "x-hwid", 128)
	if !hwidPattern.MatchString(hwid) {
		plan.Kind = "legacy"
		if user.LegacyEnabled != nil && !*user.LegacyEnabled {
			plan.Kind = "required"
		}
		return plan, nil
	}
	plan.LastSeen = now.UTC().Format("2006-01-02T15:04:05.000000Z")
	plan.Metadata = map[string]string{
		"os":         header(req.Headers, "x-device-os", 80),
		"os_version": header(req.Headers, "x-ver-os", 80),
		"model":      header(req.Headers, "x-device-model", 120),
		"user_agent": header(req.Headers, "user-agent", 200),
	}
	for i, device := range user.Devices {
		if subtle.ConstantTimeCompare([]byte(device.HWID), []byte(hwid)) == 1 {
			plan.Kind, plan.DeviceIndex = "existing", i
			return plan, nil
		}
	}
	if user.DeviceLimit > 0 && len(user.Devices) >= user.DeviceLimit {
		plan.Kind = "limit"
		return plan, nil
	}
	id, err := randomBytes(8)
	if err != nil {
		return HWIDPlan{}, err
	}
	account, err := randomBytes(12)
	if err != nil {
		return HWIDPlan{}, err
	}
	password, err := randomBytes(24)
	if err != nil {
		return HWIDPlan{}, err
	}
	plan.Kind = "new"
	plan.Device = map[string]string{
		"id":            hex.EncodeToString(id),
		"hwid":          hwid,
		"mita_username": "dev_" + hex.EncodeToString(account),
		"password":      base64.RawURLEncoding.EncodeToString(password),
		"first_seen":    plan.LastSeen,
		"last_seen":     plan.LastSeen,
	}
	for name, value := range plan.Metadata {
		plan.Device[name] = value
	}
	return plan, nil
}

func init() {
	Commands["hwid-plan"] = func(raw json.RawMessage) (any, error) {
		var req HWIDRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return PlanHWID(req, time.Now())
	}
}
