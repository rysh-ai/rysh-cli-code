// SPDX-License-Identifier: Apache-2.0

// Package productlogin keeps the per-user sign-in that `rysh login` writes
// (PD-CLI-LOGIN, sprint 0.2.35): after signing up on a product site the user
// runs one command, approves the code in the browser, and the hosted commands
// (rysh sandbox) work from any directory, with no hand edit of a config file.
//
// The sign-in lives in <user config dir>/<invoked name>/: login.yaml holds the
// server and the workspace id, and the key sits alone in api_key. The
// directory and both files are owner-only; Load refuses anything looser, and a
// symlink, as the secrets tier does. A project's own rysh.config.yaml still
// wins over this file (sandboxConn in cmd/rysh).
package productlogin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// ErrNone is returned by Load when nothing was saved: the caller says to run
// login.
var ErrNone = errors.New("not signed in")

const (
	loginFile      = "login.yaml"
	keyFile        = "api_key"
	companyFile    = "company.yaml"
	companyKeyFile = "company_key"
)

// Login is one saved sign-in.
type Login struct {
	URL         string
	WorkspaceID string
	APIKey      string
}

type loginYAML struct {
	URL         string `yaml:"url"`
	WorkspaceID string `yaml:"workspace_id"`
}

// DefaultServer is the server the command invoked as name signs in to: each
// product's own host, else the rysh server.
func DefaultServer(name string) string {
	switch name {
	case "aipod":
		return "https://aipod.run"
	case "corpex":
		return "https://corpex.cloud"
	}
	return "https://api.rysh.ai"
}

// Dir is where the command invoked as name keeps its sign-in.
func Dir(name string) (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, name), nil
}

func (l Login) check() (Login, error) {
	base, err := upstream.CheckKeyBase(l.URL)
	if err != nil {
		return Login{}, err
	}
	l.URL = base
	l.WorkspaceID = strings.TrimSpace(l.WorkspaceID)
	l.APIKey = strings.TrimSpace(l.APIKey)
	if l.WorkspaceID == "" || strings.ContainsAny(l.WorkspaceID, "\r\n") {
		return Login{}, errors.New("no workspace id")
	}
	if l.APIKey == "" || strings.ContainsAny(l.APIKey, "\r\n \t") {
		return Login{}, errors.New("no usable key")
	}
	return l, nil
}

// Save writes l under dir, the key first, so a login.yaml is never there
// without its key. Bad input writes nothing.
func Save(dir string, l Login) error {
	l, err := l.check()
	if err != nil {
		return err
	}
	if err := privfile.MkdirAllOwnerOnly(dir); err != nil {
		return err
	}
	if err := privfile.TightenDir(dir); err != nil {
		return err
	}
	if err := privfile.WriteFile(filepath.Join(dir, keyFile), []byte(l.APIKey+"\n")); err != nil {
		return err
	}
	y, err := yaml.Marshal(loginYAML{URL: l.URL, WorkspaceID: l.WorkspaceID})
	if err != nil {
		return err
	}
	return privfile.WriteFile(filepath.Join(dir, loginFile), y)
}

// Load reads the sign-in under dir: ErrNone when there is none; an error when
// the directory or a file is not owner-only, is a symlink, or does not parse.
func Load(dir string) (Login, error) {
	lf := filepath.Join(dir, loginFile)
	if _, err := os.Lstat(lf); errors.Is(err, fs.ErrNotExist) {
		return Login{}, ErrNone
	}
	kf := filepath.Join(dir, keyFile)
	for _, p := range []string{dir, lf, kf} {
		if err := privfile.Check(p); err != nil {
			return Login{}, fmt.Errorf("saved sign-in in %s: %w", dir, err)
		}
	}
	y, err := os.ReadFile(lf)
	if err != nil {
		return Login{}, err
	}
	var ly loginYAML
	if err := yaml.Unmarshal(y, &ly); err != nil {
		return Login{}, fmt.Errorf("saved sign-in %s: %w", lf, err)
	}
	k, err := os.ReadFile(kf)
	if err != nil {
		return Login{}, err
	}
	l, err := Login{URL: ly.URL, WorkspaceID: ly.WorkspaceID, APIKey: string(k)}.check()
	if err != nil {
		return Login{}, fmt.Errorf("saved sign-in in %s: %w", dir, err)
	}
	return l, nil
}

// Company is the company binding a sign-in carries on a product site whose
// approver named one of their companies (corpex binding via login, sprint
// 0.2.36): the read-only connect key a claim minted, the company it opens and
// the server it is good for. It sits beside the sign-in, in company.yaml and
// company_key, owner-only like the rest; `company` commands fall back to it
// when the directory is not bound.
type Company struct {
	ID          string
	Name        string
	Slug        string
	FQDN        string
	Server      string
	WorkspaceID string
	APIKey      string
}

type companyYAML struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	Slug        string `yaml:"slug"`
	FQDN        string `yaml:"fqdn"`
	Server      string `yaml:"server"`
	WorkspaceID string `yaml:"workspace_id"`
}

func (c Company) check() (Company, error) {
	base, err := upstream.CheckKeyBase(c.Server)
	if err != nil {
		return Company{}, err
	}
	c.Server = base
	c.ID, c.Slug = strings.TrimSpace(c.ID), strings.TrimSpace(c.Slug)
	c.WorkspaceID, c.APIKey = strings.TrimSpace(c.WorkspaceID), strings.TrimSpace(c.APIKey)
	for _, v := range []string{c.ID, c.Slug, c.WorkspaceID, c.Name, c.FQDN} {
		if strings.ContainsAny(v, "\r\n") {
			return Company{}, errors.New("a company field holds a line break")
		}
	}
	if c.ID == "" || c.Slug == "" || c.WorkspaceID == "" {
		return Company{}, errors.New("no company id, slug or workspace id")
	}
	if c.APIKey == "" || strings.ContainsAny(c.APIKey, "\r\n \t") {
		return Company{}, errors.New("no usable company key")
	}
	return c, nil
}

// SaveCompany writes c under dir, the key first, so a company.yaml is never
// there without its key. Bad input writes nothing.
func SaveCompany(dir string, c Company) error {
	c, err := c.check()
	if err != nil {
		return err
	}
	if err := privfile.MkdirAllOwnerOnly(dir); err != nil {
		return err
	}
	if err := privfile.TightenDir(dir); err != nil {
		return err
	}
	if err := privfile.WriteFile(filepath.Join(dir, companyKeyFile), []byte(c.APIKey+"\n")); err != nil {
		return err
	}
	y, err := yaml.Marshal(companyYAML{ID: c.ID, Name: c.Name, Slug: c.Slug, FQDN: c.FQDN, Server: c.Server, WorkspaceID: c.WorkspaceID})
	if err != nil {
		return err
	}
	return privfile.WriteFile(filepath.Join(dir, companyFile), y)
}

// RemoveCompany drops the company binding under dir, company.yaml first so a
// half-removed binding reads as none; removed says whether one was there.
func RemoveCompany(dir string) (removed bool, err error) {
	for _, f := range []string{companyFile, companyKeyFile} {
		err := os.Remove(filepath.Join(dir, f))
		switch {
		case err == nil:
			removed = true
		case !errors.Is(err, fs.ErrNotExist):
			return removed, err
		}
	}
	return removed, nil
}

// LoadCompany reads the company binding under dir: ErrNone when there is
// none; an error when a file is not owner-only, is a symlink, or does not parse.
func LoadCompany(dir string) (Company, error) {
	cf := filepath.Join(dir, companyFile)
	if _, err := os.Lstat(cf); errors.Is(err, fs.ErrNotExist) {
		return Company{}, ErrNone
	}
	kf := filepath.Join(dir, companyKeyFile)
	for _, p := range []string{dir, cf, kf} {
		if err := privfile.Check(p); err != nil {
			return Company{}, fmt.Errorf("saved company binding in %s: %w", dir, err)
		}
	}
	y, err := os.ReadFile(cf)
	if err != nil {
		return Company{}, err
	}
	var cy companyYAML
	if err := yaml.Unmarshal(y, &cy); err != nil {
		return Company{}, fmt.Errorf("saved company binding %s: %w", cf, err)
	}
	k, err := os.ReadFile(kf)
	if err != nil {
		return Company{}, err
	}
	c, err := Company{ID: cy.ID, Name: cy.Name, Slug: cy.Slug, FQDN: cy.FQDN, Server: cy.Server, WorkspaceID: cy.WorkspaceID, APIKey: string(k)}.check()
	if err != nil {
		return Company{}, fmt.Errorf("saved company binding in %s: %w", dir, err)
	}
	return c, nil
}
