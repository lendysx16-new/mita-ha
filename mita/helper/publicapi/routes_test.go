package publicapi

import "testing"

func TestClassify(t *testing.T) {
	token := "abcdefghijklmnop"
	path := "/sub/" + token
	for _, tc := range []struct {
		req  Request
		want Route
	}{
		{Request{Path: path, Accept: "text/html"}, Route{Kind: "yaml", Token: token}},
		{Request{Path: path, Accept: "TEXT/HTML", FetchMode: "navigate"}, Route{Kind: "html", Token: token}},
		{Request{Path: path, Raw: true, Accept: "text/html", FetchDest: "document"}, Route{Kind: "yaml", Token: token}},
		{Request{Path: path, Raw: true, Web: true}, Route{Kind: "html", Token: token}},
		{Request{Path: path + "/assets/vendor/hooks.mjs"}, Route{Kind: "asset", Token: token, Asset: "vendor/hooks.mjs"}},
		{Request{Path: path + "/assets/vendor/query.mjs"}, Route{Kind: "not-found"}},
		{Request{Path: path + "/assets/vendor/preact.mjs"}, Route{Kind: "asset", Token: token, Asset: "vendor/preact.mjs"}},
		{Request{Path: path + "/assets/../../admin.html"}, Route{Kind: "not-found"}},
		{Request{Path: path + "/download/karing/linux-amd64-deb"}, Route{Kind: "download", Token: token, Client: "karing", Target: "linux-amd64-deb"}},
		{Request{Path: "/sub/short", FetchDest: "document"}, Route{Kind: "not-found-html"}},
	} {
		if got := Classify(tc.req); got != tc.want {
			t.Errorf("%+v: got %+v, want %+v", tc.req, got, tc.want)
		}
	}
}
