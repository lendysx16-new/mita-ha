package adminapi

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSessionLifecycle(t *testing.T) {
	s := Server{Username: "admin", Password: "a-long-test-password-for-admin", IPs: []string{"127.0.0.1"}}
	call := func(path, body, cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Cookie", cookie)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	login := call("/api/login", `{"username":"admin","password":"a-long-test-password-for-admin"}`, "")
	if login.Code != 200 {
		t.Fatal(login.Code)
	}
	cookie := login.Result().Cookies()[0]
	if cookie.Secure || cookie.MaxAge != int(SessionSeconds) {
		t.Fatal("incompatible tunnel cookie")
	}
	header := cookie.Name + "=" + cookie.Value
	if call("/api/logout", "{}", header).Code != 200 || call("/api/logout", "{}", header).Code != 401 {
		t.Fatal("session replay after logout")
	}
	old := time.Now().Add(-12 * time.Hour)
	expired := s.sessions.issue(old)
	if s.sessions.valid(expired, time.Now()) {
		t.Fatal("expired session accepted")
	}
}

func TestBasicAndLoginShareFailureLimit(t *testing.T) {
	s := Server{Username: "admin", Password: "a-long-test-password-for-admin", IPs: []string{"127.0.0.1"}}
	for i := 0; i < 21; i++ {
		r := httptest.NewRequest("GET", "/api/state", nil)
		if i%2 == 0 {
			r.SetBasicAuth("admin", "incorrect")
		} else {
			r = httptest.NewRequest("POST", "/api/login", strings.NewReader("{}"))
			r.Header.Set("Content-Type", "application/json")
		}
		r.RemoteAddr = "127.0.0.1:1000"
		r.Header.Set("X-Forwarded-For", strings.Repeat("x", i))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		expected := 401
		if i == 20 {
			expected = 429
		}
		if w.Code != expected {
			t.Fatal(i, w.Code)
		}
	}
}
