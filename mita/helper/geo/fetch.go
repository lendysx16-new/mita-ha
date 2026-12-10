package geo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mita/helper/netguard"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mita/helper/errs"
	"mita/helper/py"
)

const (
	refreshInterval = 24 * time.Hour
	maxJSONBytes    = 4 * 1024 * 1024
	jsonTimeout     = 8 * time.Second
	datTimeout      = 30 * time.Second
)

var (
	maxDatBytes      int64 = 128 * 1024 * 1024
	datRedirectHosts       = map[string]bool{"objects.githubusercontent.com": true, "release-assets.githubusercontent.com": true}
	now                    = time.Now
)

func testOrigin(target string) string {
	origin := os.Getenv("MITA_HELPER_TEST_GEO_ORIGIN")
	if origin == "" {
		return target
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return target
	}
	return strings.TrimRight(origin, "/") + "/" + parsed.Host + parsed.EscapedPath()
}

func transport(timeout time.Duration) *http.Transport {
	dial := netguard.Dial(timeout)
	if origin, err := url.Parse(os.Getenv("MITA_HELPER_TEST_GEO_ORIGIN")); err == nil && net.ParseIP(origin.Hostname()).IsLoopback() {
		local := net.Dialer{Timeout: timeout}
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == origin.Host {
				return local.DialContext(ctx, network, address)
			}
			return netguard.Dial(timeout)(ctx, network, address)
		}
	}
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
}

type statusError struct{ code int }

func (e statusError) Error() string { return "HTTP " + strconv.Itoa(e.code) }

func get(target string, timeout time.Duration, redirect func(*url.URL) bool) (*http.Response, context.CancelFunc, error) {
	client := &http.Client{
		Transport: transport(timeout),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if redirect == nil || len(via) >= 10 || !redirect(req.URL) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, testOrigin(target), nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "mita-geo")
	response, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		response.Body.Close()
		cancel()
		return nil, nil, statusError{response.StatusCode}
	}
	return response, cancel, nil
}

type idleReader struct {
	reader  io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (r idleReader) Read(p []byte) (int, error) {
	r.timer.Reset(r.timeout)
	return r.reader.Read(p)
}

func readLimited(response *http.Response, cancel context.CancelFunc, timeout time.Duration, limit int64, out io.Writer) (int64, error) {
	timer := time.AfterFunc(timeout, cancel)
	defer timer.Stop()
	defer cancel()
	defer response.Body.Close()
	return io.Copy(out, io.LimitReader(idleReader{response.Body, timer, timeout}, limit+1))
}

func FetchJSON(item string) (py.Value, error) {
	urls, err := NormalizeURLs(py.Marshal([]string{item}))
	if err != nil {
		return nil, err
	}
	target := urls[0]
	label := Label(target)
	response, cancel, err := get(target, jsonTimeout, nil)
	if err != nil {
		var status statusError
		if errors.As(err, &status) {
			hint := ""
			if status.code == 404 {
				hint = " (no such category?)"
			}
			return nil, errs.Invalidf("could not download %s: HTTP %d%s", label, status.code, hint)
		}
		return nil, errs.Invalidf("could not download %s", label)
	}
	var body strings.Builder
	size, err := readLimited(response, cancel, jsonTimeout, maxJSONBytes, &body)
	if err != nil {
		return nil, errs.Invalidf("could not download %s", label)
	}
	if size > maxJSONBytes {
		return nil, errs.Invalidf("%s exceeds %d MiB", label, maxJSONBytes/(1024*1024))
	}
	source, err := py.ParseValue([]byte(body.String()))
	if err != nil {
		return nil, errs.Invalidf("%s is not valid JSON", label)
	}
	return ValidateRuleSet(source, label)
}

func ValidateRuleSet(source py.Value, label string) (py.Value, error) {
	invalid := errs.Invalidf("%s is not a sing-box source rule set (version 1-3 with rules)", label)
	dict, ok := source.(*py.Dict)
	if !ok {
		return nil, invalid
	}
	version, _ := dict.Get("version")
	number, ok := version.(json.Number)
	if !ok || (number.String() != "1" && number.String() != "2" && number.String() != "3") {
		return nil, invalid
	}
	rules, _ := dict.Get("rules")
	list, ok := rules.([]py.Value)
	if !ok || len(list) == 0 {
		return nil, invalid
	}
	for _, rule := range list {
		if _, ok := rule.(*py.Dict); !ok {
			return nil, invalid
		}
	}
	return source, nil
}

func CacheDir(dataDir string) string {
	return filepath.Join(dataDir, "geo-cache")
}

func lockKind(dir, kind string) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "."+kind+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		file.Close()
	}, nil
}

func FetchDat(kind, target string, force bool, dataDir string) (string, error) {
	dir := CacheDir(dataDir)
	unlock, err := lockKind(dir, kind)
	if err != nil {
		return "", errs.Invalidf("could not download %s.dat", kind)
	}
	defer unlock()
	path, metaPath := filepath.Join(dir, kind+".dat"), filepath.Join(dir, kind+".json")
	meta := loadMeta(metaPath)
	if !force && meta.URL == target && now().Sub(time.Unix(0, int64(meta.Downloaded*1e9))) < refreshInterval {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	temp, err := os.CreateTemp(dir, "."+kind+".*.download")
	if err != nil {
		return "", errs.Invalidf("could not download %s.dat", kind)
	}
	defer os.Remove(temp.Name())
	size, err := downloadDat(kind, target, temp)
	if closeErr := temp.Close(); err == nil && closeErr != nil {
		err = errs.Invalidf("could not download %s.dat", kind)
	}
	if err != nil {
		return "", err
	}
	if size == 0 {
		return "", errs.Invalidf("%s.dat is empty", kind)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return "", errs.Invalidf("could not download %s.dat", kind)
	}
	record := &py.Dict{}
	record.Set("url", target)
	record.Set("downloaded", py.Float(float64(now().UnixNano())/1e9))
	record.Set("downloaded_at", UTCNow())
	record.Set("bytes", size)
	if err := WriteJSON(metaPath, record); err != nil {
		return "", errs.Invalidf("could not download %s.dat", kind)
	}
	return path, nil
}

func downloadDat(kind, target string, out io.Writer) (int64, error) {
	response, cancel, err := get(target, datTimeout, redirectAllowed)
	if err != nil {
		var status statusError
		if errors.As(err, &status) {
			return 0, errs.Invalidf("could not download %s.dat: HTTP %d", kind, status.code)
		}
		return 0, errs.Invalidf("could not download %s.dat", kind)
	}
	size, err := readLimited(response, cancel, datTimeout, maxDatBytes, out)
	if err != nil {
		return 0, errs.Invalidf("could not download %s.dat", kind)
	}
	if size > maxDatBytes {
		return 0, errs.Invalidf("%s.dat exceeds %d MiB", kind, maxDatBytes/(1024*1024))
	}
	return size, nil
}

func redirectAllowed(u *url.URL) bool {
	if os.Getenv("MITA_HELPER_TEST_GEO_ORIGIN") != "" {
		return true
	}
	host := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && (datHosts[host] || datRedirectHosts[host])
}

type datMeta struct {
	URL        string
	Downloaded float64
}

func loadMeta(path string) datMeta {
	var meta datMeta
	data, err := os.ReadFile(path)
	if err != nil {
		return meta
	}
	value, err := py.ParseValue(data)
	dict, ok := value.(*py.Dict)
	if err != nil || !ok {
		return meta
	}
	if u, ok := dict.Get("url"); ok {
		meta.URL, _ = u.(string)
	}
	if d, ok := dict.Get("downloaded"); ok {
		switch v := d.(type) {
		case py.Float:
			meta.Downloaded = float64(v)
		case json.Number:
			meta.Downloaded, _ = v.Float64()
		}
	}
	return meta
}

func UTCNow() string {
	return py.ISOTime(now())
}

func WriteJSON(path string, value py.Value) error {
	temp := path + ".tmp"
	if err := os.WriteFile(temp, py.DumpIndented(value), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(temp, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func describeKind(kind, name string, err error) error {
	var invalid errs.Invalid
	if errors.As(err, &invalid) {
		return errs.Invalidf("%s:%s: %s", kind, name, invalid.Msg)
	}
	return fmt.Errorf("%s:%s: %w", kind, name, err)
}
