package web

import (
	"fmt"
	"net/http"
)

func (h *handler) routesSEO(mux *http.ServeMux) {
	mux.HandleFunc("GET /robots.txt", h.robotsTxt)
	mux.HandleFunc("GET /sitemap.xml", h.sitemapXML)
	mux.HandleFunc("GET /healthz", h.healthz)
}

func (h *handler) baseURL(r *http.Request) string {
	if h.publicURL != "" {
		return h.publicURL
	}
	scheme := "http"
	if h.isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (h *handler) robotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	base := h.baseURL(r)
	fmt.Fprintf(w, "User-agent: *\nAllow: /\nDisallow: /docs\nDisallow: /goals\nDisallow: /notes\nDisallow: /folders\nDisallow: /settings\nDisallow: /lock\nSitemap: %s/sitemap.xml\n", base)
}

func (h *handler) sitemapXML(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	base := h.baseURL(r)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url>
    <loc>%s/</loc>
  </url>
</urlset>
`, base)
}

func (h *handler) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}
