package publicapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mita/helper/catalog"
	"mita/helper/errs"
	"mita/helper/httpguard"
	"mita/helper/store"
)

type Server struct {
	limit    httpguard.Window
	total    httpguard.Window
	DataDir  string
	Users    string
	WebDir   string
	Resolver *catalog.Resolver
	Dynamic  http.Handler
	Clients  json.RawMessage
	Reload   func() (bool, string, error)
}

func (s *Server) tokenExists(ctx context.Context, token string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lease, err := store.LockDirectory(ctx, s.DataDir, false)
	if err != nil {
		return false, err
	}
	defer lease.Close()
	raw, err := store.Read(s.Users, json.RawMessage("[]"), true)
	if err != nil {
		return false, err
	}
	var users []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &users); err != nil || users == nil {
		return false, errors.New("invalid users state")
	}
	found := false
	for _, user := range users {
		var name, storedToken string
		if len(user["username"]) == 0 || user["username"][0] != '"' || json.Unmarshal(user["username"], &name) != nil {
			return false, errors.New("invalid users state")
		}
		if json.Unmarshal(user["token"], &storedToken) == nil {
			found = found || subtle.ConstantTimeCompare([]byte(storedToken), []byte(token)) == 1
		}
	}
	return found, nil
}

func respondJSON(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func firstQuery(values url.Values, key string) string {
	for _, value := range values[key] {
		if value != "" {
			return value
		}
	}
	return ""
}

func clientAddress(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.Unmap()
	if peer.IsLoopback() {
		values := r.Header.Values("X-Forwarded-For")
		if len(values) > 0 {
			last := values[len(values)-1]
			if ip, err := netip.ParseAddr(strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])); err == nil && ip.Zone() == "" {
				return ip.Unmap().String()
			}
		}
	}
	return peer.String()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.limit.Allow(clientAddress(r), 600, true) || !s.total.Allow("public", 6000, true) {
		respondJSON(w, 429, "too many requests")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		respondJSON(w, http.StatusNotImplemented, "unsupported method")
		return
	}
	query := r.URL.Query()
	route := Classify(Request{
		Path:      r.URL.EscapedPath(),
		Raw:       firstQuery(query, "raw") == "1",
		Web:       firstQuery(query, "web") == "1",
		Accept:    r.Header.Get("Accept"),
		FetchMode: r.Header.Get("Sec-Fetch-Mode"),
		FetchDest: r.Header.Get("Sec-Fetch-Dest"),
	})
	switch route.Kind {
	case "html", "yaml":
		if s.Clients == nil && s.Dynamic != nil {
			w.Header().Del("Cache-Control")
			s.Dynamic.ServeHTTP(w, r)
			return
		}
		s.serveProfile(w, r, route.Kind, route.Token)
	case "not-found-html":
		page, err := os.ReadFile(filepath.Join(s.WebDir, "not-found.html"))
		if err != nil {
			respondJSON(w, http.StatusInternalServerError, "internal error")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(page)
	case "not-found":
		respondJSON(w, http.StatusNotFound, "not found")
	case "asset", "download":
		valid, err := s.tokenExists(r.Context(), route.Token)
		if err != nil {
			respondJSON(w, http.StatusServiceUnavailable, "subscription service unavailable")
			return
		}
		if !valid {
			respondJSON(w, http.StatusNotFound, "subscription not found")
			return
		}
		if route.Kind == "asset" {
			data, err := os.ReadFile(filepath.Join(s.WebDir, "assets", route.Asset))
			if err != nil {
				respondJSON(w, http.StatusNotFound, "asset not found")
				return
			}
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(data)
			return
		}
		location, err := s.Resolver.Resolve(route.Client, route.Target)
		if err != nil {
			var invalid errs.Invalid
			if errors.As(err, &invalid) {
				respondJSON(w, http.StatusNotFound, invalid.Msg)
			} else {
				respondJSON(w, http.StatusBadGateway, err.Error())
			}
			return
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}
}

func ServeInherited() error {
	fd, err := strconv.Atoi(os.Getenv("MITA_HTTP_LISTEN_FD"))
	if err != nil || fd < 3 {
		return errors.New("invalid inherited HTTP listener")
	}
	file := os.NewFile(uintptr(fd), "mita-public")
	if file == nil {
		return errors.New("missing inherited HTTP listener")
	}
	listener, err := net.FileListener(file)
	file.Close()
	if err != nil {
		return err
	}
	defer listener.Close()

	upstream, err := url.Parse(os.Getenv("MITA_HTTP_UPSTREAM"))
	if err != nil || upstream.Scheme != "http" || upstream.Hostname() != "127.0.0.1" || upstream.Port() == "" {
		return errors.New("invalid private subscription endpoint")
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		w.Header().Set("Cache-Control", "no-store")
		respondJSON(w, http.StatusServiceUnavailable, "subscription service unavailable")
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		response.Header.Set("Cache-Control", "no-store")
		return nil
	}
	data, err := os.ReadFile(os.Getenv("MITA_HTTP_CATALOG"))
	if err != nil {
		return fmt.Errorf("load public catalog: %w", err)
	}
	resolver, err := catalog.NewResolver(data, &http.Client{Timeout: 10 * time.Second}, "https://api.github.com")
	if err != nil {
		return err
	}
	var catalogDocument struct{ Clients []map[string]json.RawMessage }
	if err := json.Unmarshal(data, &catalogDocument); err != nil {
		return err
	}
	clients, err := catalog.Public(catalogDocument.Clients)
	if err != nil {
		return err
	}
	encodedClients, err := json.Marshal(clients)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler: &Server{
			DataDir:  os.Getenv("MITA_HTTP_DATA_DIR"),
			Users:    os.Getenv("MITA_HTTP_USERS"),
			WebDir:   os.Getenv("MITA_HTTP_WEB_DIR"),
			Resolver: resolver,
			Dynamic:  proxy,
			Clients:  encodedClients,
		},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
