// SPDX-License-Identifier: Apache-2.0

package web

// Skills catalog API (SKL, design note out/channels-skl-design.md): browse the
// registry and install packages into the workspace. Reads are open behind the
// usual host guard and auth; install and uninstall need control mode. The
// web never passes Force, and consent for a sensitive package comes from the
// verified archive, asked for in two steps.

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/registry"
)

// packageDescriptionMax caps an index description (untrusted text).
const packageDescriptionMax = 300

// SetPackages wires the packages API to a workspace: its rysh dir (where
// packages install) and the registry index URL.
func (s *Server) SetPackages(ryshDir, indexURL string) {
	s.packagesMu.Lock()
	defer s.packagesMu.Unlock()
	s.packagesRyshDir, s.packagesIndexURL = ryshDir, indexURL
}

func (s *Server) packagesTarget() (ryshDir, indexURL string, ok bool) {
	s.packagesMu.RLock()
	defer s.packagesMu.RUnlock()
	return s.packagesRyshDir, s.packagesIndexURL, s.packagesRyshDir != "" && s.packagesIndexURL != ""
}

// registerPackagesAPI mounts /api/packages.
func (s *Server) registerPackagesAPI(r gin.IRouter) {
	api := r.Group("/api/packages")
	api.GET("", s.handlePackagesSearch)
	api.GET("/installed", s.handlePackagesInstalled)
	ctl := api.Group("", s.requireControl())
	ctl.POST("/install", s.handlePackagesInstall)
	ctl.POST("/uninstall", s.handlePackagesUninstall)
}

// cleanDescription makes an index description safe plain text: control and
// format characters become spaces, space runs collapse, and it is capped.
func cleanDescription(d string) string {
	d = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, d)
	d = strings.Join(strings.Fields(d), " ")
	if r := []rune(d); len(r) > packageDescriptionMax {
		d = string(r[:packageDescriptionMax-1]) + "…"
	}
	return d
}

type packageRow struct {
	Name        string `json:"name"`
	Latest      string `json:"latest,omitempty"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	Installed   string `json:"installed"` // installed version, "" if not
	// SKILL-STORE: the install's verdict from the lock. signed (with signer) = a verified rysh.pkg.sig at install;
	// unsigned = installed without one; unchecked = not installed (the index never carries trust, design 126).
	Trust  string `json:"trust"`
	Signer string `json:"signer,omitempty"`
}

// verdict is the trust of an installed lock entry, or unchecked when the package is not installed.
func verdict(e registry.LockEntry, installed bool) (trust, signer string) {
	switch {
	case !installed:
		return "unchecked", ""
	case e.Signer != "":
		return "signed", e.Signer
	}
	return "unsigned", ""
}

func packagesUnavailable(c *gin.Context) {
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": "packages are not available in this session"})
}

func (s *Server) handlePackagesSearch(c *gin.Context) {
	ryshDir, indexURL, ok := s.packagesTarget()
	if !ok {
		packagesUnavailable(c)
		return
	}
	idx, err := registry.FetchIndex(indexURL, 0)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	lock, err := registry.LoadLock(ryshDir)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rows := []packageRow{}
	for _, r := range idx.Search(c.Query("q")) {
		e, installed := lock.Packages[r.Name]
		trust, signer := verdict(e, installed)
		rows = append(rows, packageRow{Name: r.Name, Latest: r.Latest, Type: r.Type,
			Description: cleanDescription(r.Description), Installed: e.Version, Trust: trust, Signer: signer})
	}
	c.JSON(http.StatusOK, gin.H{"packages": rows})
}

func (s *Server) handlePackagesInstalled(c *gin.Context) {
	ryshDir, _, ok := s.packagesTarget()
	if !ok {
		packagesUnavailable(c)
		return
	}
	lock, err := registry.LoadLock(ryshDir)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rows := []packageRow{}
	for name, e := range lock.Packages {
		trust, signer := verdict(e, true)
		rows = append(rows, packageRow{Name: name, Type: e.Type, Installed: e.Version, Trust: trust, Signer: signer})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	c.JSON(http.StatusOK, gin.H{"packages": rows})
}

func (s *Server) handlePackagesInstall(c *gin.Context) {
	ryshDir, indexURL, ok := s.packagesTarget()
	if !ok {
		packagesUnavailable(c)
		return
	}
	// No force field: the web cannot override a checksum or consent.
	var req struct {
		Spec string `json:"spec"`
		Yes  bool   `json:"yes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "spec must be @namespace/name[@version]"})
		return
	}
	if _, _, err := registry.SplitSpec(req.Spec); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "spec must be @namespace/name[@version]"})
		return
	}
	res, err := registry.InstallSpec(indexURL, req.Spec, ryshDir, registry.Options{Yes: req.Yes})
	var ce *registry.ConsentError
	switch {
	case errors.As(err, &ce):
		// The consent is bound to the exact version it was read from: the client
		// sends this spec back with yes, so a newer release published between
		// the two requests cannot ride on consent given for this one.
		body := gin.H{"needs_consent": true, "consent": ce.Summary, "sensitive": true,
			"error": "this package asks for sensitive access; review it and install again with yes"}
		if ce.Manifest != nil {
			body["spec"] = ce.Manifest.Name + "@" + ce.Manifest.Version
			body["version"] = ce.Manifest.Version
			// 15722 C-1: the verdict on THIS archive; only a key trusted for its namespace makes it signed.
			body["trust"] = "unsigned"
			if k := ce.Manifest.Signer(); k != "" {
				body["trust"], body["signer"] = "signed", k
			}
		}
		c.JSON(http.StatusConflict, body)
		return
	case err != nil:
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	body := gin.H{"name": res.Name, "version": res.Version, "type": res.Type, "path": res.Path,
		"consent": res.Consent, "sensitive": res.Sensitive, "warnings": res.Warnings}
	if res.Signer != "" {
		body["signer"] = res.Signer
	}
	switch res.Type {
	case "agent":
		body["next"] = "##agent spawn " + registry.InstallName(res.Name)
	case "mcp":
		body["next"] = "##mcp approve " + registry.InstallName(res.Name)
	}
	c.JSON(http.StatusOK, gin.H{"installed": body})
}

func (s *Server) handlePackagesUninstall(c *gin.Context) {
	ryshDir, _, ok := s.packagesTarget()
	if !ok {
		packagesUnavailable(c)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || !registry.IsNamespaced(req.Name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name must be @namespace/name"})
		return
	}
	if err := registry.Uninstall(ryshDir, req.Name); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"uninstalled": req.Name})
}
