package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestFrontendRoutes(t *testing.T) {
	files := fstest.MapFS{"console/rags.html": {Data: []byte("RAGs")}, "index.html": {Data: []byte("home")}, "studio.html": {Data: []byte("studio")}, "console/langflow.html": {Data: []byte("Langflow")}, "console/langflow.txt": {Data: []byte("component payload")}, "studio/edit.html": {Data: []byte("editor")}, "_next/static/app.js": {Data: []byte("code")}}
	handler := frontendHandler(files)
	for _, tc := range []struct {
		path     string
		status   int
		location string
	}{
		{"/", 302, "/console"}, {"/blog", 404, ""}, {"/blog/read?slug=first", 404, ""}, {"/studio", 200, ""},
		{"/console/rags", 200, ""}, {"/console/langflow", 200, ""}, {"/console/langflow.txt", 200, ""}, {"/studio/edit?post=first", 200, ""},
		{"/blogs.html?tag=Go", 404, ""}, {"/blog.html?slug=first", 404, ""},
		{"/editorial.html", 404, ""}, {"/blog/", 404, ""}, {"/studio/", 308, "/studio"},
		{"/console/langflow/?return_to=https%3A%2F%2Fevil.test", 308, "/console/langflow?return_to=https%3A%2F%2Fevil.test"},
		{"//evil.test/", 404, ""}, {"/%2f%2fevil.test/", 404, ""},
		{"https://evil.test/studio/", 308, "/studio"},
		{"/missing", 404, ""}, {"/blog/read.html", 404, ""}, {"/_next/static/app.js", 200, ""}, {"/_next/static/", 404, ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, newTestRequest(http.MethodGet, tc.path, nil))
			if w.Code != tc.status || w.Header().Get("Location") != tc.location {
				t.Fatalf("got %d %s", w.Code, w.Header().Get("Location"))
			}
		})
	}
}

func TestUnknownAddressShowsAPage(t *testing.T) {
	files := fstest.MapFS{"404.html": {Data: []byte("the page with a way back")}, "console.html": {Data: []byte("console")}, "console/rags.html": {Data: []byte("RAGs")}, "_next/static/app.js": {Data: []byte("code")}}
	browser := "text/html,application/xhtml+xml,*/*;q=0.8"
	for _, tc := range []struct {
		name, method, path, accept string
		page                       bool
	}{
		{"a mistyped page", http.MethodGet, "/console/overview", browser, true},
		{"a trailing slash", http.MethodGet, "/console/overview/", browser, true},
		{"a page that the export lacks", http.MethodGet, "/console/logs", browser, true},
		{"an old address", http.MethodGet, "/blog.html?slug=first", browser, true},
		{"the page itself", http.MethodGet, "/404.html", browser, true},
		{"a folder", http.MethodGet, "/_next/static", browser, true},
		{"only the headers", http.MethodHead, "/missing", browser, true},
		{"a script", http.MethodGet, "/_next/static/old.js", "*/*", false},
		{"an image", http.MethodGet, "/old.png", "image/avif,image/*,*/*;q=0.8", false},
		{"no preference", http.MethodGet, "/missing", "", false},
		{"HTML is refused", http.MethodGet, "/missing", "application/json, text/html;q=0", false},
		{"HTML is refused with decimals", http.MethodGet, "/missing", "text/html; q=0.000, */*", false},
		{"HTML as second choice", http.MethodGet, "/missing", "application/json, text/html;q=0.1", true},
		{"HTML only in another character set", http.MethodGet, "/missing", "text/html;charset=iso-8859-1, text/html;q=0", false},
		{"HTML in this character set", http.MethodGet, "/missing", "text/html;charset=\"UTF-8\"", true},
		{"HTML refused in this character set", http.MethodGet, "/missing", "text/html, text/html;charset=utf-8;q=0", false},
		{"HTML refused except in this character set", http.MethodGet, "/missing", "text/html;q=0, text/html;charset=utf-8", true},
		{"HTML refused after this character set", http.MethodGet, "/missing", "text/html;charset=utf-8, text/html;q=0", true},
		{"HTML another variant of HTML", http.MethodGet, "/missing", "text/html;level=1, text/plain", false},
		{"HTML another variant in this character set", http.MethodGet, "/missing", "text/html;level=1;charset=utf-8", false},
		{"HTML between two others", http.MethodGet, "/missing", "application/json, text/html, */*", true},
		{"capital letters", http.MethodGet, "/missing", "TEXT/HTML", true},
		{"another type with that name in it", http.MethodGet, "/missing", "text/html-fragment", false},
		{"HTML in a quoted value, then refused", http.MethodGet, "/missing", `application/json;profile="a,text/html,b", text/html;q=0`, false},
		{"HTML behind a quoted quote", http.MethodGet, "/missing", `application/json;profile="a\",text/html,b"`, false},
		{"HTML after a quoted value", http.MethodGet, "/missing", `application/json;profile="a,b", text/html`, true},
		{"an unknown API route", http.MethodGet, "/api/v1/nothing", browser, false},
		{"a write", http.MethodPost, "/missing", browser, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRequest(tc.method, tc.path, nil)
			r.Header.Set("Accept", tc.accept)
			w := httptest.NewRecorder()
			frontendHandler(files).ServeHTTP(w, r)
			want, kind := "404 page not found\n", "text/plain; charset=utf-8"
			if tc.page {
				want, kind = "the page with a way back", "text/html; charset=utf-8"
			}
			if tc.method == http.MethodHead {
				want = ""
			}
			if w.Code != http.StatusNotFound || w.Body.String() != want || w.Header().Get("Content-Type") != kind {
				t.Fatalf("got %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
			}
			// A stored answer must not be given to somebody who asks for the other one.
			if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Vary") != "Accept" {
				t.Fatalf("can be stored: %v", w.Header())
			}
		})
	}
	w := httptest.NewRecorder()
	r := newTestRequest(http.MethodGet, "/missing", nil)
	r.Header.Set("Accept", browser)
	frontendHandler(fstest.MapFS{}).ServeHTTP(w, r)
	if w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Vary") != "Accept" {
		t.Fatalf("an export without the page: got %d %q %v", w.Code, w.Body.String(), w.Header())
	}
}
