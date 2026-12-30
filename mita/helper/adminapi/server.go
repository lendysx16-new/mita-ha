package adminapi

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mita/helper/connections"
	"mita/helper/httpguard"
)

type Server struct {
	limit             httpguard.Window
	sessions          sessions
	Username          string
	Password          string
	IPs               []string
	WebDir            string
	DataDir           string
	Backend           http.Handler
	RestartIngress    func() (bool, string, error)
	CheckIngressPorts func(connections.Options, bool) error
	ReloadIngress     func() (bool, string, error)
	Clients           func() (map[string][]string, map[string]string)
	FetchSubscription func(string, map[string]string) (string, error)
	DBStatusDir       string
	Routing           *RoutingController
	HysteriaStatus    func() map[string]any
}

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]string{"error": message})
}

func (s *Server) page(w http.ResponseWriter, name string, status int, asset bool) {
	data, err := os.ReadFile(filepath.Join(s.WebDir, name))
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if asset {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
	}
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func jsonContent(r *http.Request) bool {
	kind, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(kind), "application/json")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !Allowed(host, s.IPs) {
		fail(w, 403, "the admin UI only answers local requests (use an SSH tunnel)")
		return
	}
	if utf8.RuneCountInString(s.Password) < 24 {
		fail(w, 503, "admin password is not configured")
		return
	}
	switch r.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		fail(w, 501, "unsupported method")
		return
	}
	path := r.URL.EscapedPath()
	var token string
	if c, err := r.Cookie("mita_session"); err == nil {
		token = c.Value
	}
	basicHeader := r.Header.Get("Authorization")
	attempt := basicHeader != "" || (path == "/api/login" && r.Method == "POST")
	if attempt && !s.limit.Allow(host, 20, false) {
		fail(w, 429, "too many authentication attempts")
		return
	}
	basic := Basic(basicHeader, s.Username, s.Password)
	if basicHeader != "" && !basic && !s.limit.Allow(host, 20, true) {
		fail(w, 429, "too many authentication attempts")
		return
	}
	auth := basic || s.sessions.valid(token, time.Now())
	if path == "/login" && r.Method == "GET" {
		if auth {
			w.Header().Set("Location", "/")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(303)
		} else {
			s.page(w, "login.html", 200, false)
		}
		return
	}
	if path == "/api/login" && r.Method == "POST" {
		if !jsonContent(r) {
			fail(w, 415, "Content-Type must be application/json")
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 4097))
		if err != nil || len(data) > 4096 {
			fail(w, 400, "request size is invalid")
			return
		}
		if len(data) == 0 {
			data = []byte("{}")
		}
		var body map[string]json.RawMessage
		if !utf8.Valid(data) || json.Unmarshal(data, &body) != nil {
			fail(w, 400, "invalid JSON body")
			return
		}
		if body == nil {
			fail(w, 400, "JSON body must be an object")
			return
		}
		if !Equal(stringValue(body["username"]), s.Username) || !Equal(stringValue(body["password"]), s.Password) {
			if (basicHeader == "" || basic) && !s.limit.Allow(host, 20, true) {
				fail(w, 429, "too many authentication attempts")
				return
			}
			fail(w, 401, "Incorrect username or password")
			return
		}
		value := s.sessions.issue(time.Now())
		if value == "" {
			fail(w, 503, "session capacity reached")
			return
		}
		w.Header().Set("Set-Cookie", fmt.Sprintf("mita_session=%s; Path=/; HttpOnly; SameSite=Strict; Max-Age=%d", value, SessionSeconds))
		reply(w, 200, map[string]bool{"ok": true})
		return
	}
	if !auth {
		if path == "/" && r.Method == "GET" {
			s.page(w, "login.html", 200, false)
		} else {
			fail(w, 401, "admin credentials required")
		}
		return
	}
	if path == "/api/logout" && r.Method == "POST" {
		if !jsonContent(r) {
			fail(w, 415, "Content-Type must be application/json")
			return
		}
		s.sessions.revoke(token)
		for _, prefix := range []string{"/", "/admin"} {
			w.Header().Add("Set-Cookie", "mita_session=; Path="+prefix+"; HttpOnly; SameSite=Strict; Max-Age=0")
		}
		reply(w, 200, map[string]bool{"ok": true})
		return
	}
	match := Classify(r.Method, path)
	if match.Name == "" {
		if len(match.Allow) > 0 {
			w.Header().Set("Allow", strings.Join(match.Allow, ", "))
			fail(w, 405, "method not allowed")
		} else if r.Method == "GET" && !strings.HasPrefix(path, "/api/") {
			s.page(w, "not-found.html", 404, false)
		} else {
			fail(w, 404, "not found")
		}
		return
	}
	if r.Method != "GET" && !jsonContent(r) {
		fail(w, 415, "Content-Type must be application/json")
		return
	}
	switch match.Name {
	case "page":
		s.page(w, "admin.html", 200, false)
	case "asset":
		s.page(w, filepath.Join("assets", match.Params["asset"]), 200, true)
	case "get_state", "restart_mita", "add_outbound", "update_outbound", "delete_outbound", "test_outbound", "test_outbound_candidate":
		if s.Routing != nil {
			s.routingRoute(w, r, match)
		} else if s.Backend != nil {
			w.Header().Del("Cache-Control")
			s.Backend.ServeHTTP(w, r)
		} else {
			fail(w, 503, "routing unavailable")
		}
	case "update_settings":
		s.updateSettings(w, r)
	case "get_traffic", "get_user_traffic", "get_device_traffic":
		s.traffic(w, r, match)
	case "outbound_subscription", "outbound_subscription_source":
		s.subscription(w, r, match)
	case "get_log_db", "get_backup":
		s.databaseStatus(w, match.Name)
	case "create_user", "rotate_token", "reset_password", "update_user", "delete_device", "delete_user":
		s.mutateUser(w, r, match)
	case "get_notifications", "update_notifications", "test_notification", "get_smtp_notifications", "update_smtp_notifications", "test_smtp_notification":
		s.notification(w, r, match.Name)
	default:
		w.Header().Del("Cache-Control")
		if s.Backend != nil {
			s.Backend.ServeHTTP(w, r)
		} else {
			fail(w, 503, "operation unavailable")
		}
	}
}

func ServeInherited() error {
	fd, err := strconv.Atoi(os.Getenv("MITA_HTTP_LISTEN_FD"))
	if err != nil || fd < 3 {
		return fmt.Errorf("invalid inherited admin listener")
	}
	file := os.NewFile(uintptr(fd), "mita-admin")
	listener, err := net.FileListener(file)
	file.Close()
	if err != nil {
		return err
	}
	defer listener.Close()
	target, err := url.Parse(os.Getenv("MITA_HTTP_UPSTREAM"))
	if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || target.Port() == "" {
		return fmt.Errorf("invalid admin backend")
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		w.Header().Set("Cache-Control", "no-store")
		fail(w, 503, "admin backend unavailable")
	}
	ips := []string{"127.0.0.1", "::1"}
	for _, ip := range strings.Split(os.Getenv("MITA_ADMIN_ALLOWED_IPS"), ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			ips = append(ips, ip)
		}
	}
	username := os.Getenv("MITA_ADMIN_USERNAME")
	if username == "" {
		username = "admin"
	}
	server := &http.Server{
		Handler: &Server{
			Username: username, Password: os.Getenv("MITA_ADMIN_PASSWORD"), IPs: ips,
			WebDir: os.Getenv("MITA_HTTP_WEB_DIR"), DataDir: os.Getenv("MITA_HTTP_DATA_DIR"), Backend: proxy,
			DBStatusDir: os.Getenv("MITA_DB_STATUS_DIR"),
		},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	return server.Serve(listener)
}
