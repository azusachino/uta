// Package config loads uta's own settings from uta.toml: the sites `uta site`
// checks, builds and previews, the shared mise config `uta toolchain check`
// compares every checkout against, and the GitHub owners whose skill
// repositories the workstation maintains.
//
// Settings come in two layers, lowest precedence first: the user's file, under
// $XDG_CONFIG_HOME/uta (or ~/.config/uta), then the workstation root's, under
// .config/uta. A key in the root file overrides the user file; a key neither
// sets keeps its zero value. A missing file is not an error; an unknown key is.
//
// The repository's platform.toml stays a catalog of repos, refs, hosts and
// groups: what a checkout contains, not how this machine builds it. An entry
// here may name a catalog repo with `repo`, and its declared paths are then
// relative to that checkout ([CheckoutBase]).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/azusachino/uta/internal/workstation"
)

const (
	// Dir is uta's own config directory, inside the XDG config home and inside
	// a workstation root.
	Dir = "uta"
	// File is the settings file this package reads.
	File = "uta.toml"
)

// UserDir returns the directory holding the user's uta settings: xdgConfigHome/uta
// when xdgConfigHome is set, else home/.config/uta.
func UserDir(home, xdgConfigHome string) string {
	if xdgConfigHome != "" {
		return filepath.Join(xdgConfigHome, Dir)
	}
	return filepath.Join(home, ".config", Dir)
}

// Paths returns the settings files to layer for name, lowest precedence first:
// the user's under userDir, then the workstation root's under .config/uta. A
// file that is not there is skipped by Decode and Load, so a machine may set a
// value the root never mentions, or the other way round. An empty root skips
// the workspace layer, so a general command works outside a workspace.
func Paths(userDir, root, name string) []string {
	paths := []string{filepath.Join(userDir, name)}
	if root != "" {
		paths = append(paths, filepath.Join(root, ".config", Dir, name))
	}
	return paths
}

// Settings is the whole of uta.toml. SiteOrder carries the [site.*] ids in file
// order, lowest layer first; it is filled by Load and is not a TOML key.
type Settings struct {
	Site      map[string]Site `toml:"site"`
	Toolchain Toolchain       `toml:"toolchain"`
	Skills    Skills          `toml:"skills"`
	Trilium   Trilium         `toml:"trilium"`
	SiteOrder []string        `toml:"-"`
}

// Trilium holds the [trilium] table: the instance `uta trilium` calls and the
// environment variable that carries its ETAPI token. The URL has no default
// because no setup belongs in the binary; a missing URL is a usage error. An
// empty token_env means the default TRILIUM_API_TOKEN, and an unset variable
// sends no Authorization header, which an instance with authentication
// disabled accepts.
type Trilium struct {
	URL      string `toml:"url"`
	TokenEnv string `toml:"token_env"`
}

// DefaultTriliumTokenEnv is the environment variable `uta trilium` reads when
// [trilium] token_env declares none.
const DefaultTriliumTokenEnv = "TRILIUM_API_TOKEN"

// Site is one [site.<id>] entry: a site `uta site` checks, builds and previews
// from its own directory. Every path is relative to the entry's base, the root
// or the checkout `repo` names, so a settings file says where a site lives
// without naming a machine's layout.
type Site struct {
	// ID is the table key, the name a command selects the site by.
	ID      string
	Label   string              `toml:"label"`
	Aliases []string            `toml:"aliases"`
	Repo    string              `toml:"repo"`
	Dir     string              `toml:"dir"`
	Dist    string              `toml:"dist"`
	Port    int                 `toml:"port"`
	Slot    int                 `toml:"slot"`
	Build   []string            `toml:"build"`
	Env     []string            `toml:"env"`
	Verbs   map[string][]string `toml:"verbs"`
}

// DirPath returns the site's own directory under base, the directory its paths
// are relative to. An empty dir is base itself.
func (s Site) DirPath(base string) string {
	if s.Dir == "" {
		return base
	}
	return s.under(base, s.Dir)
}

// DistPath returns the site's build output under base, or "" when the entry
// declares none: a site with no dist is built on every preview.
func (s Site) DistPath(base string) string { return s.under(base, s.Dist) }

// under joins a base-relative path to base. An absolute path is kept as it is:
// a declared path is answered by the same rule everywhere.
func (s Site) under(base, path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

// Toolchain holds the [toolchain] table: the shared mise config every
// checkout's pins are compared with, the catalog repo its path is relative to,
// and the documented exceptions to it.
type Toolchain struct {
	Repo       string            `toml:"repo"`
	Shared     string            `toml:"shared"`
	Exceptions map[string]string `toml:"exceptions"`
}

// CheckoutBase returns the directory an entry's declared paths are relative to:
// the checkout of the [repo.<name>] entry its `repo` key names, or root when it
// names none.
//
// key is the uta.toml key that named the repo, so an unknown name is reported
// where it was set together with the names the catalog does declare. Nothing is
// read when an entry names no repo, so a catalog this run does not need is
// never a new way for it to fail.
func CheckoutBase(root, key, repo string) (string, error) {
	if repo == "" {
		return root, nil
	}
	cat, err := workstation.LoadCatalog(filepath.Join(root, workstation.CatalogFile))
	if err != nil {
		return "", err
	}
	entry, ok := cat.Repos[repo]
	if !ok {
		known := "none"
		if names := cat.RepoNames(); len(names) > 0 {
			known = strings.Join(names, ", ")
		}
		return "", fmt.Errorf("%s = %q is not a [repo.*] entry in platform.toml; known repos: %s", key, repo, known)
	}
	return entry.Path(root), nil
}

// Skills holds the [skills] table: the GitHub owners whose repositories the
// workstation maintains itself.
type Skills struct {
	Owners []string `toml:"owners"`
}

// Load reads uta.toml's layers for root and returns the merged settings.
//
// home and xdgConfigHome are the caller's, so a test points both at temp
// directories and no run reads the machine's real file by accident.
func Load(home, xdgConfigHome, root string) (Settings, error) {
	var merged Settings
	for _, path := range Paths(UserDir(home, xdgConfigHome), root, File) {
		layer, err := readLayer(path)
		if err != nil {
			return Settings{}, err
		}
		if layer == nil {
			continue
		}
		merged.merge(*layer)
	}
	merged.normalize()
	return merged, nil
}

// Decode reads every existing file in paths into dst, in order, so a later file
// overrides an earlier one. A missing file is skipped; an unknown key is an
// error naming the file that carries it.
//
// This is the seam another uta-owned file reuses with its own struct: the
// layered lookup is the same for every config file, only the name changes.
func Decode(paths []string, dst any) error {
	for _, path := range paths {
		if _, _, err := readFile(path, dst); err != nil {
			return err
		}
	}
	return nil
}

// SiteList returns the [site.*] entries in the order the layers named them.
func (s Settings) SiteList() []Site {
	sites := make([]Site, 0, len(s.SiteOrder))
	for _, id := range s.SiteOrder {
		sites = append(sites, s.Site[id])
	}
	return sites
}

// layer is one decoded file plus the keys it set. The key list is what makes a
// higher layer override exactly the fields it declares: decoding a second file
// for the same struct replaces a map entry wholesale, so [site.<id>] has to be
// merged field by field.
type layer struct {
	settings Settings
	order    []string
	set      map[string]bool
}

// has reports whether this layer declared the key at parts.
func (l layer) has(parts ...string) bool { return l.set[strings.Join(parts, "\x00")] }

// readLayer decodes one settings file, or returns nil when it is not there.
func readLayer(path string) (*layer, error) {
	l := &layer{}
	md, found, err := readFile(path, &l.settings)
	if err != nil || !found {
		return nil, err
	}
	l.set = make(map[string]bool, len(md.Keys()))
	for _, key := range md.Keys() {
		l.set[strings.Join(key, "\x00")] = true
		if len(key) >= 2 && key[0] == "site" && !slices.Contains(l.order, key[1]) {
			l.order = append(l.order, key[1])
		}
	}
	return l, nil
}

// readFile decodes one file strictly into dst, reporting whether the file was
// there at all.
func readFile(path string, dst any) (toml.MetaData, bool, error) {
	md, err := toml.DecodeFile(path, dst)
	if err != nil {
		if os.IsNotExist(err) {
			return toml.MetaData{}, false, nil
		}
		return toml.MetaData{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		names := make([]string, len(unknown))
		for i, key := range unknown {
			names[i] = key.String()
		}
		return toml.MetaData{}, false, fmt.Errorf("%s: unknown key(s): %s", path, strings.Join(names, ", "))
	}
	return md, true, nil
}

// merge overlays one layer onto the settings built so far: keys it declares win,
// the rest of the accumulated value stays.
func (s *Settings) merge(l layer) {
	if s.Site == nil {
		s.Site = make(map[string]Site, len(l.settings.Site))
	}
	for _, id := range l.order {
		src := l.settings.Site[id]
		current, ok := s.Site[id]
		if !ok {
			s.Site[id] = src
			s.SiteOrder = append(s.SiteOrder, id)
			continue
		}
		s.Site[id] = mergeSite(current, src, l, id)
	}

	if l.has("toolchain", "repo") {
		s.Toolchain.Repo = l.settings.Toolchain.Repo
	}
	if l.has("toolchain", "shared") {
		s.Toolchain.Shared = l.settings.Toolchain.Shared
	}
	for key, reason := range l.settings.Toolchain.Exceptions {
		if s.Toolchain.Exceptions == nil {
			s.Toolchain.Exceptions = make(map[string]string, len(l.settings.Toolchain.Exceptions))
		}
		s.Toolchain.Exceptions[key] = reason
	}

	if l.has("skills", "owners") {
		s.Skills.Owners = l.settings.Skills.Owners
	}

	if l.has("trilium", "url") {
		s.Trilium.URL = l.settings.Trilium.URL
	}
	if l.has("trilium", "token_env") {
		s.Trilium.TokenEnv = l.settings.Trilium.TokenEnv
	}
}

// mergeSite overrides the fields of one site that this layer declared. Verbs are
// merged per verb, so a root file may add a target to a verb the user file
// declared.
func mergeSite(current, src Site, l layer, id string) Site {
	if l.has("site", id, "label") {
		current.Label = src.Label
	}
	if l.has("site", id, "aliases") {
		current.Aliases = src.Aliases
	}
	if l.has("site", id, "repo") {
		current.Repo = src.Repo
	}
	if l.has("site", id, "dir") {
		current.Dir = src.Dir
	}
	if l.has("site", id, "dist") {
		current.Dist = src.Dist
	}
	if l.has("site", id, "port") {
		current.Port = src.Port
	}
	if l.has("site", id, "slot") {
		current.Slot = src.Slot
	}
	if l.has("site", id, "build") {
		current.Build = src.Build
	}
	if l.has("site", id, "env") {
		current.Env = src.Env
	}
	for verb, goals := range src.Verbs {
		if current.Verbs == nil {
			current.Verbs = make(map[string][]string, len(src.Verbs))
		}
		current.Verbs[verb] = goals
	}
	return current
}

// normalize fills in each site's id and its label fallback, and keeps nil slices
// and maps nil so a caller can tell "declared empty" from "not declared".
func (s *Settings) normalize() {
	sites := make(map[string]Site, len(s.Site))
	for id, site := range s.Site {
		site.ID = id
		site.Aliases = slices.Clone(site.Aliases)
		site.Build = slices.Clone(site.Build)
		site.Env = slices.Clone(site.Env)
		if site.Label == "" {
			site.Label = id
		}
		verbs := make(map[string][]string, len(site.Verbs))
		for verb, goals := range site.Verbs {
			verbs[verb] = slices.Clone(goals)
		}
		site.Verbs = verbs
		sites[id] = site
	}
	s.Site = sites

	exceptions := make(map[string]string, len(s.Toolchain.Exceptions))
	for key, reason := range s.Toolchain.Exceptions {
		exceptions[key] = reason
	}
	s.Toolchain.Exceptions = exceptions

	s.Skills.Owners = slices.Clone(s.Skills.Owners)

	if s.Trilium.TokenEnv == "" {
		s.Trilium.TokenEnv = DefaultTriliumTokenEnv
	}
}
