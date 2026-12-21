package api

import (
	"embed"
	"io/fs"
	"net/http"
)

// The browser UI is a static, read-only page. It holds no data: it calls the
// API with a bearer token the user enters, so the page itself needs no auth.
//
//go:embed ui
var uiFiles embed.FS

// uiCSP forbids inline scripts and every origin but this server, so text that
// comes from jobs (prompts, results) can never run as code in the page.
const uiCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; " +
	"connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func uiHandler() http.Handler {
	sub, err := fs.Sub(uiFiles, "ui")
	if err != nil {
		panic(err) // the embedded directory is fixed at build time
	}
	files := http.StripPrefix("/ui/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", uiCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}
