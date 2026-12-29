package httpapi

import (
	"io/fs"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// acceptsHTML reports whether an Accept header names HTML pages, as browsers do
// when a person opens an address. A wildcard is no such request.
func acceptsHTML(header http.Header) bool {
	accepts, matched := false, -1
	for _, item := range headerItems(strings.Join(header.Values("Accept"), ",")) {
		kind, parameters, err := mime.ParseMediaType(item)
		if err != nil || kind != "text/html" {
			continue
		}
		weight := parameters["q"]
		delete(parameters, "q")
		// The page is HTML in UTF-8 and nothing more special. The entry that says
		// most about it decides.
		if charset, named := parameters["charset"]; len(parameters) > 1 || len(parameters) == 1 && !named || named && !strings.EqualFold(charset, "utf-8") || len(parameters) <= matched {
			continue
		}
		quality, err := strconv.ParseFloat(weight, 64)
		accepts, matched = weight == "" || err == nil && quality > 0, len(parameters)
	}
	return accepts
}

// headerItems splits a header at its commas. One in a quoted value does not count.
func headerItems(value string) []string {
	var items []string
	start, quoted := 0, false
	for at := 0; at < len(value); at++ {
		switch {
		case value[at] == '"':
			quoted = !quoted
		case quoted && value[at] == '\\':
			at++
		case value[at] == ',' && !quoted:
			items = append(items, value[start:at])
			start = at + 1
		}
	}
	return append(items, value[start:])
}

// Application pages are authored in React and exported by Next.js. The gateway
// serves page routes and navigation payloads after API and workspace handlers.
func frontendHandler(files fs.FS) http.Handler {
	assets := http.FileServer(http.FS(files))
	// The install ships no marketing pages: "/" goes to the console, and
	// sign-in middleware sends anyone not signed in to the sign-in page.
	pages := map[string]string{"/login": "login.html", "/workspace": "workspace.html", "/api-docs": "api-docs.html", "/console": "console.html", "/studio": "studio.html"}
	for _, view := range []string{"projects", "pipelines", "pipeline-editor", "logs", "models", "functions", "applications", "images", "agents", "agent-definitions", "rags", "agent-teams", "team-runs", "agent-designer", "langflow", "features", "storage", "realtime", "catalog", "platform", "access", "profile", "settings", "blogs"} {
		pages["/console/"+view] = "console/" + view + ".html"
	}
	for _, view := range []string{"posts", "drafts", "reviews", "media", "authors", "settings", "new", "edit"} {
		pages["/studio/"+view] = "studio/" + view + ".html"
	}
	// A person who opens an unknown address gets a page with a way back. Scripts,
	// images and API clients get the short text.
	notFound := func(w http.ResponseWriter, r *http.Request) {
		// The same address has two answers, and a page can exist after an update.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Add("Vary", "Accept")
		page, err := fs.ReadFile(files, "404.html")
		reads := r.Method == http.MethodGet || r.Method == http.MethodHead
		if err != nil || !reads || strings.HasPrefix(r.URL.Path, "/api/") || !acceptsHTML(r.Header) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		if r.Method == http.MethodGet {
			_, _ = w.Write(page)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.Path
		if route == "/" {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/console", http.StatusFound)
			return
		}
		if strings.HasSuffix(route, "/") {
			if _, ok := pages[strings.TrimSuffix(route, "/")]; ok {
				target := strings.TrimSuffix(route, "/")
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				// #nosec G710 -- The path must exactly match the fixed pages allowlist above; the query cannot change its origin.
				http.Redirect(w, r, target, http.StatusPermanentRedirect)
				return
			}
		}
		if file, ok := pages[route]; ok {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			data, err := fs.ReadFile(files, file)
			if err != nil {
				notFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
			return
		}
		// A folder of the export is not a page either.
		if file, err := fs.Stat(files, strings.TrimPrefix(route, "/")); err != nil || file.IsDir() || strings.HasSuffix(route, ".html") {
			notFound(w, r)
			return
		}
		// Next.js static exports include text component payloads for client navigation.
		// They contain build-time UI only; authenticated data remains behind the API.
		if strings.HasSuffix(route, ".txt") {
			w.Header().Set("Content-Type", "text/x-component; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
		}
		if strings.HasPrefix(route, "/_next/static/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		assets.ServeHTTP(w, r)
	})
}
