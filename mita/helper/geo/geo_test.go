package geo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mita/helper/errs"
	"mita/helper/py"
)

func wantError(t *testing.T, err error, message string) {
	t.Helper()
	var invalid errs.Invalid
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Msg, message) {
		t.Fatalf("want error containing %q, got %v", message, err)
	}
}

func pb(field int, value any) []byte {
	varint := func(n uint64) []byte {
		var out []byte
		for {
			b := byte(n & 0x7f)
			n >>= 7
			if n != 0 {
				out = append(out, b|0x80)
				continue
			}
			return append(out, b)
		}
	}
	switch v := value.(type) {
	case int:
		return append(varint(uint64(field)<<3), varint(uint64(v))...)
	case string:
		value = []byte(v)
	}
	data := value.([]byte)
	return append(append(varint(uint64(field)<<3|2), varint(uint64(len(data)))...), data...)
}

func join(parts ...[]byte) []byte {
	var out []byte
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

type domain struct {
	kind  int
	value string
	attrs []string
}

func geositeDat(categories map[string][]domain, order []string) []byte {
	var out []byte
	for _, code := range order {
		entry := pb(1, code)
		for _, d := range categories[code] {
			msg := join(pb(1, d.kind), pb(2, d.value))
			for _, attr := range d.attrs {
				msg = append(msg, pb(3, join(pb(1, attr), pb(2, 1)))...)
			}
			entry = append(entry, pb(2, msg)...)
		}
		out = append(out, pb(1, entry)...)
	}
	return out
}

type cidr struct {
	ip     string
	prefix int
}

func geoipDat(code string, cidrs []cidr, reverse bool) []byte {
	entry := pb(1, code)
	for _, c := range cidrs {
		addr := netip.MustParseAddr(c.ip)
		entry = append(entry, pb(2, join(pb(1, addr.AsSlice()), pb(2, c.prefix)))...)
	}
	if reverse {
		entry = append(entry, pb(3, 1)...)
	}
	return pb(1, entry)
}

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func asJSON(t *testing.T, value py.Value) string {
	t.Helper()
	encoded, err := value.(*py.Dict).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestReadDatCategories(t *testing.T) {
	site := write(t, "geosite.dat", geositeDat(map[string][]domain{
		"CN": {{2, "baidu.com", nil}},
		"RU-BLOCKED": {{2, "Blocked.example", nil}, {3, "Exact.example", nil}, {0, "keyword", nil},
			{1, "^re$", nil}, {2, "cn-only.example", []string{"cn"}}},
	}, []string{"CN", "RU-BLOCKED"}))
	got, err := ReadDatCategory(site, "geosite", "ru-blocked")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"version": 2, "rules": [{"domain_keyword": ["keyword"], "domain_regex": ["^re$"], "domain_suffix": ["blocked.example", "cn-only.example"], "domain": ["exact.example"]}]}`; asJSON(t, got) != want {
		t.Fatalf("got %s", asJSON(t, got))
	}
	got, _ = ReadDatCategory(site, "geosite", "ru-blocked@cn")
	if want := `{"version": 2, "rules": [{"domain_suffix": ["cn-only.example"]}]}`; asJSON(t, got) != want {
		t.Fatalf("got %s", asJSON(t, got))
	}
	_, err = ReadDatCategory(site, "geosite", "missing")
	wantError(t, err, "no category 'missing' in geosite.dat")

	ip := write(t, "geoip.dat", join(
		geoipDat("RU-BLOCKED", []cidr{{"198.51.100.7", 24}, {"2001:db8::", 32}, {"0.0.0.0", 0}}, false),
		geoipDat("REV", []cidr{{"10.0.0.0", 8}}, true)))
	got, _ = ReadDatCategory(ip, "geoip", "ru-blocked")
	if want := `{"version": 2, "rules": [{"ip_cidr": ["198.51.100.0/24", "2001:db8::/32"]}]}`; asJSON(t, got) != want {
		t.Fatalf("got %s", asJSON(t, got))
	}
	_, err = ReadDatCategory(ip, "geoip", "rev")
	wantError(t, err, "reverse-match GeoIP categories are not supported")
	_, err = ReadDatCategory(write(t, "bad.dat", []byte{0x0a, 0xff, 0xff, 0xff, 0xff, 0x0f}), "geosite", "x")
	wantError(t, err, "corrupt .dat file")
	_, err = ReadDatCategory(write(t, "empty.dat", nil), "geosite", "x")
	wantError(t, err, "geosite.dat is empty")
}

func TestLargeDatCategoryIsLinear(t *testing.T) {
	domains := make([]domain, 200000)
	for i := range domains {
		domains[i] = domain{2, "d" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + strconv.Itoa(i) + ".example", nil}
	}
	path := write(t, "big.dat", geositeDat(map[string][]domain{"BIG": domains}, []string{"BIG"}))
	started := time.Now()
	value, err := ReadDatCategory(path, "geosite", "big")
	if err != nil {
		t.Fatal(err)
	}
	if domainsCount, _ := Counts(value); domainsCount != len(domains) {
		t.Fatalf("count %d", domainsCount)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("took %s", elapsed)
	}
}

func TestStoreRuleSetMatchesPython(t *testing.T) {
	dir := t.TempDir()
	first, _ := py.ParseValue([]byte(`{"version": 2, "rules": [{"domain_suffix": ["a.example"]}]}`))
	again, _ := py.ParseValue([]byte(`{"rules": [{"domain_suffix": ["a.example"]}], "version": 2}`))
	name, digest, err := StoreRuleSet(first, dir)
	if err != nil {
		t.Fatal(err)
	}
	if digest != "7cd0fc8305791cd74b18ce63468ab4a3a8e475181c5291fd4e5a661fb0b0ef30" || name != digest[:32]+".json" {
		t.Fatalf("digest must equal Python's sha256(json.dumps(sort_keys=True)): %s", digest)
	}
	if other, _, _ := StoreRuleSet(again, dir); other != name {
		t.Fatal("key order does not change the file")
	}
	content, _ := os.ReadFile(filepath.Join(RulesDir(dir), name))
	if want := "{\n  \"version\": 2,\n  \"rules\": [\n    {\n      \"domain_suffix\": [\n        \"a.example\"\n      ]\n    }\n  ]\n}\n"; string(content) != want {
		t.Fatalf("file must match storage.write_json:\n%s", content)
	}
	unicode, _ := py.ParseValue([]byte(`{"version": 3, "rules": [{"domain": ["\u041f\u0440\u0438\u043c\u0435\u0440.\u0440\u0444", "\ud83d\ude00", "\u007f", 1.5, 1e20, 0.0001, 1e-5]}]}`))
	if got := string(py.DumpsSorted(unicode)); got != "{\"rules\": [{\"domain\": [\"\\u041f\\u0440\\u0438\\u043c\\u0435\\u0440.\\u0440\\u0444\", \"\\ud83d\\ude00\", \"\\u007f\", 1.5, 1e+20, 0.0001, 1e-05]}], \"version\": 3}" {
		t.Fatalf("Python json.dumps form: %s", got)
	}
}

func TestCountsAndValidation(t *testing.T) {
	source, _ := py.ParseValue([]byte(`{"version": 2, "rules": [{"domain": ["a"], "domain_suffix": "b", "ip_cidr": ["1.0.0.0/8", "2.0.0.0/8"]},
		{"type": "logical", "rules": [{"domain_keyword": ["k"]}]}]}`))
	if domains, ranges := Counts(source); domains != 3 || ranges != 2 {
		t.Fatalf("%d %d", domains, ranges)
	}
	for _, bad := range []string{`{"rules": []}`, `{"version": 9, "rules": [{}]}`, `{"version": 2, "rules": "x"}`, `[]`, `{"version": true, "rules": [{}]}`} {
		value, _ := py.ParseValue([]byte(bad))
		_, err := ValidateRuleSet(value, "x")
		wantError(t, err, "x is not a sing-box source rule set (version 1-3 with rules)")
	}
}

type origin struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

func serve(t *testing.T, handler func(w http.ResponseWriter, path string)) *origin {
	t.Helper()
	o := &origin{}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.requests = append(o.requests, r.URL.Path)
		o.mu.Unlock()
		handler(w, r.URL.Path)
	}))
	t.Cleanup(o.Close)
	t.Setenv("MITA_HELPER_TEST_GEO_ORIGIN", o.URL)
	return o
}

func (o *origin) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.requests)
}

func TestFetchJSON(t *testing.T) {
	serve(t, func(w http.ResponseWriter, path string) {
		switch {
		case strings.HasSuffix(path, "/nope.json"):
			http.NotFound(w, nil)
		case strings.HasSuffix(path, "/moved.json"):
			w.Header().Set("Location", "https://evil.example/x.json")
			w.WriteHeader(http.StatusFound)
		case strings.HasSuffix(path, "/big.json"):
			_, _ = w.Write([]byte(strings.Repeat(" ", maxJSONBytes+1)))
		case strings.HasSuffix(path, "/broken.json"):
			_, _ = w.Write([]byte("{"))
		case strings.HasSuffix(path, "/trailing.json"):
			_, _ = w.Write([]byte(`{"version": 2, "rules": [{"domain": ["a"]}]} garbage`))
		default:
			_, _ = w.Write([]byte(`{"version": 2, "rules": [{"domain": ["a"]}]}`))
		}
	})
	if _, err := FetchJSON("geosite:youtube"); err != nil {
		t.Fatal(err)
	}
	_, err := FetchJSON("geosite:nope")
	wantError(t, err, "could not download geosite:nope: HTTP 404 (no such category?)")
	_, err = FetchJSON("https://raw.githubusercontent.com/o/r/main/moved.json")
	wantError(t, err, "could not download https://raw.githubusercontent.com/o/r/main/moved.json: HTTP 302")
	_, err = FetchJSON("geosite:big")
	wantError(t, err, "geosite:big exceeds 4 MiB")
	_, err = FetchJSON("geosite:broken")
	wantError(t, err, "geosite:broken is not valid JSON")
	_, err = FetchJSON("geosite:trailing")
	wantError(t, err, "geosite:trailing is not valid JSON")
}

func TestFetchDatCachesFollowsAllowedRedirectsAndLimitsSize(t *testing.T) {
	var redirect string
	o := serve(t, func(w http.ResponseWriter, path string) {
		switch {
		case strings.Contains(path, "redirect"):
			w.Header().Set("Location", redirect)
			w.WriteHeader(http.StatusFound)
		case strings.HasSuffix(path, "empty.dat"):
		default:
			_, _ = w.Write([]byte("DATA-" + path))
		}
	})
	dir := t.TempDir()
	datURL := "https://github.com/o/r/releases/latest/download/geosite.dat"
	path, err := FetchDat("geosite", datURL, false, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FetchDat("geosite", datURL, false, dir); err != nil || o.count() != 1 {
		t.Fatalf("cached copy is reused within a day: %v %d", err, o.count())
	}
	if _, err := FetchDat("geosite", datURL, true, dir); err != nil || o.count() != 2 {
		t.Fatalf("force downloads again: %v %d", err, o.count())
	}
	now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	t.Cleanup(func() { now = time.Now })
	if _, err := FetchDat("geosite", datURL, false, dir); err != nil || o.count() != 3 {
		t.Fatalf("a day-old copy is replaced: %v %d", err, o.count())
	}
	now = time.Now
	data, _ := os.ReadFile(path)
	if string(data) != "DATA-/github.com/o/r/releases/latest/download/geosite.dat" {
		t.Fatalf("content %q", data)
	}
	meta, _ := os.ReadFile(filepath.Join(dir, "geo-cache", "geosite.json"))
	if !strings.Contains(string(meta), `"url": "`+datURL+`"`) || !strings.Contains(string(meta), `"bytes": 57`) {
		t.Fatalf("meta %s", meta)
	}

	maxDatBytes = 3
	t.Cleanup(func() { maxDatBytes = 128 * 1024 * 1024 })
	_, err = FetchDat("geoip", "https://github.com/o/r/releases/latest/download/geoip.dat", false, dir)
	wantError(t, err, "geoip.dat exceeds 0 MiB")
	if _, err := os.Stat(filepath.Join(dir, "geo-cache", "geoip.dat")); err == nil {
		t.Fatal("an oversized download leaves no file")
	}
	maxDatBytes = 128 * 1024 * 1024
	_, err = FetchDat("geoip", "https://github.com/o/r/empty.dat", false, dir)
	wantError(t, err, "geoip.dat is empty")

	t.Setenv("MITA_HELPER_TEST_GEO_ORIGIN", "")
	allowed := redirectAllowed
	for target, want := range map[string]bool{
		"https://release-assets.githubusercontent.com/x": true, "https://github.com/x": true,
		"https://evil.example/x.dat": false, "http://github.com/x.dat": false,
	} {
		parsed, _ := url.Parse(target)
		if allowed(parsed) != want {
			t.Fatalf("%s: want %v", target, want)
		}
	}
}

func TestPrefetchAndMerge(t *testing.T) {
	o := serve(t, func(w http.ResponseWriter, path string) {
		_, _ = w.Write([]byte(`{"version": 2, "rules": [{"domain": ["` + filepath.Base(path) + `"]}]}`))
	})
	dir := t.TempDir()
	body := json.RawMessage(`{"egress": {"rules": [{"geoUrls": ["geosite:a", "geoip:b"], "action": "DIRECT"}, "x"]}}`)
	downloaded, err := Prefetch(PrefetchRequest{Body: body, Settings: json.RawMessage(`{}`), DataDir: dir})
	if err != nil || downloaded.Len() != 2 || o.count() != 2 {
		t.Fatalf("%v %v %d", err, downloaded, o.count())
	}
	settings := py.NewObject()
	settings.Set("egress", json.RawMessage(`{"rules": [{"geoUrls": ["`+CategoryURL("geosite", "a")+`"]}]}`))
	settings.SetValue("geo_snapshots", downloaded)
	again, err := Prefetch(PrefetchRequest{Body: body, Settings: py.Marshal(settings), DataDir: dir})
	if err != nil || again.Len() != 0 || o.count() != 2 {
		t.Fatalf("stored lists are not downloaded again: %v %v %d", err, again.Keys(), o.count())
	}
	_, err = Prefetch(PrefetchRequest{Body: json.RawMessage(`{"egress": {"rules": [{"geoUrls": ["bad"]}]}}`), DataDir: dir})
	wantError(t, err, "'bad' is not a category")

	merge := Merge(RefreshRequest{Settings: py.Marshal(settings), Fresh: py.Marshal(downloaded)})
	if !merge.Changed || merge.Snapshots.Len() != 1 {
		t.Fatalf("a stored list no policy uses is dropped: %+v", merge)
	}
	refreshed := Refresh(RefreshRequest{Settings: py.Marshal(settings), DataDir: dir})
	if refreshed.Fresh.Len() != 1 || len(refreshed.Log) != 0 {
		t.Fatalf("%+v", refreshed)
	}
	changed := py.NewObject()
	changed.Set(CategoryURL("geosite", "a"), json.RawMessage(`{"source": "json", "sha256": "new"}`))
	merge = Merge(RefreshRequest{Settings: py.Marshal(settings), Fresh: py.Marshal(changed)})
	if !merge.Changed || !reflect.DeepEqual(merge.Snapshots.Keys(), []string{CategoryURL("geosite", "a")}) {
		t.Fatalf("%+v", merge)
	}
}

func TestNormalizeURLsAndSources(t *testing.T) {
	got, err := NormalizeURLs(json.RawMessage(`["geosite:YouTube", " geoip:telegram ", "https://github.com/o/r/blob/main/x.json",
		"https://raw.githubusercontent.com/o/r/main/x.json"]`))
	want := []string{CategoryURL("geosite", "youtube"), CategoryURL("geoip", "telegram"), "https://raw.githubusercontent.com/o/r/main/x.json"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v %v", got, err)
	}
	for input, message := range map[string]string{
		`["geosite:"]`: "is not a category", `["youtube"]`: "is not a category",
		`["http://raw.githubusercontent.com/o/r/m/x.json"]`:       "use an HTTPS GitHub link to a source JSON file",
		`["https://raw.githubusercontent.com@evil/o/r/m/x.json"]`: "use github.com/.../blob/... or raw.githubusercontent.com",
		`["https://github.com/o/r/blob/main/%2e%2e/x.json"]`:      "use an HTTPS GitHub link to a source JSON file",
		`["https://raw.githubusercontent.com/o/r/x.json"]`:        "Geo links must point to a source .json file",
		`"geosite:a"`: "provide up to 8", `[5]`: "invalid GitHub Geo URL",
	} {
		_, err := NormalizeURLs(json.RawMessage(input))
		wantError(t, err, message)
	}
	sources, err := NormalizeSources(json.RawMessage(`{"geoip": " https://cdn.jsdelivr.net/a.dat ", "geosite": ""}`))
	if err != nil || string(py.Marshal(sources)) != `{"geoip":"https://cdn.jsdelivr.net/a.dat"}` {
		t.Fatalf("%v %v", py.Marshal(sources), err)
	}
	for _, bad := range []string{"http://github.com/a.dat", "https://evil.example/a.dat", "https://github.com/a.txt",
		"https://user@github.com/a.dat", "https://github.com:8443/a.dat"} {
		_, err := NormalizeSources(py.Marshal(map[string]string{"geosite": bad}))
		wantError(t, err, "geosite.dat must be an https link to a .dat file on GitHub or jsDelivr")
	}
}

func TestGeoRejectsPrivateDial(t *testing.T) {
	t.Setenv("MITA_HELPER_TEST_GEO_ORIGIN", "")
	for _, address := range []string{"127.0.0.1:443", "[::1]:443"} {
		_, err := transport(time.Second).DialContext(context.Background(), "tcp", address)
		if err == nil || !strings.Contains(err.Error(), "public") {
			t.Fatalf("private dial %s: %v", address, err)
		}
	}
}
