// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"
)

// G1b (0.2.20): the installable web UI. The manifest and the home-screen icons come from the embedded web build
// (rysh-cli-app public/) and are public app shell (isAppShell): static files, no data. Icon names are one plain
// path segment ending in .png, so nothing else in the embed can be reached through /icons/.

var pwaIconRE = regexp.MustCompile(`^/icons/[A-Za-z0-9_-]{1,64}\.png$`)

func isPWAPath(p string) bool {
	return p == "/manifest.webmanifest" || pwaIconRE.MatchString(p)
}

func registerPWA(r gin.IRouter) {
	r.GET("/manifest.webmanifest", func(c *gin.Context) {
		serveEmbedded(c, "static/manifest.webmanifest", "application/manifest+json")
	})
	r.GET("/icons/:name", func(c *gin.Context) {
		if !pwaIconRE.MatchString(c.Request.URL.Path) {
			c.Status(http.StatusNotFound)
			return
		}
		serveEmbedded(c, "static"+c.Request.URL.Path, "image/png")
	})
}

func serveEmbedded(c *gin.Context, name, ctype string) {
	data, err := staticFiles.ReadFile(name)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, ctype, data)
}
