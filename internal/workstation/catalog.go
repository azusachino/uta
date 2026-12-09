package workstation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Clone shelves under the workstation root.
const (
	// RepoDir holds [repo.*] checkouts: projects you work in.
	RepoDir = "vendor"
	// RefDir holds [ref.*] clones: other people's repositories you only read.
	RefDir = "refs"
)

// Uncategorised is the domain of a [ref.*] with no domain declared. Kept
// working rather than rejected: a new reference is worth capturing before you
// have decided what subject it belongs to.
const Uncategorised = "uncategorised"

// ValidClasses lists the repository autonomy classes defined in platform.toml:
// what a repo's class lets an agent do without asking.
var ValidClasses = []string{"personal", "live", "external"}

// ErrCloneURL reports a catalog URL that is neither an SSH address nor an
// explicit local path. Shared by the sync and refs features so both refuse the
// same transports, with the same message.
var ErrCloneURL = errors.New("Git source must use SSH or an explicit local path")

// githubWebURL matches a GitHub web URL and captures owner and repository.
var githubWebURL = regexp.MustCompile(`^https://github\.com/([\w.-]+)/([\w.-]+?)(\.git)?/?$`)

// localOrSSHURL matches a user@host:path address; the other accepted forms are
// checked by prefix in CloneURL.
var localOrSSHURL = regexp.MustCompile(`^[\w.-]+@[\w.-]+:[\w./-]+$`)

// CloneURL turns a catalog URL into the address git is allowed to clone from.
//
// A GitHub web URL is translated to SSH; an SSH address or an explicit local
// path passes through; anything else is refused, so a network transport such as
// https never becomes an implicit fallback.
func CloneURL(url string) (string, error) {
	if match := githubWebURL.FindStringSubmatch(url); match != nil {
		return "git@github.com:" + match[1] + "/" + match[2] + ".git", nil
	}
	for _, prefix := range []string{"ssh://", "file://", "/", "./", "../"} {
		if strings.HasPrefix(url, prefix) {
			return url, nil
		}
	}
	if localOrSSHURL.MatchString(url) {
		return url, nil
	}
	return "", ErrCloneURL
}

// Repo represents one [repo.<name>] entry in platform.toml: a project you work
// in, as a plain clone under vendor/<name>/ with its own remote and branch.
type Repo struct {
	Name   string
	URL    string   `toml:"url"`
	Branch string   `toml:"branch"`
	Class  string   `toml:"class"`
	Gist   string   `toml:"gist"`
	Stack  []string `toml:"stack"`
}

// Rel returns the checkout path relative to the workstation root.
func (r Repo) Rel() string { return RepoDir + "/" + r.Name }

// Path returns the checkout's absolute path under root.
func (r Repo) Path(root string) string { return filepath.Join(root, RepoDir, r.Name) }

// Vendored reports whether the entry has a checkout of its own: vendor/ is
// gitignored, so only the nested .git says the clone is there.
func (r Repo) Vendored(root string) bool { return hasGit(r.Path(root)) }

// Ref represents one [ref.<name>] entry: another person's public repository,
// read-only, cloned under refs/<category>/<name>/ with no pin and usually no
// branch. Category is the clone-shelf grouping; domain is the subject area the
// reference is read for.
type Ref struct {
	Name     string
	URL      string `toml:"url"`
	Gist     string `toml:"gist"`
	Category string `toml:"category"`
	Domain   string `toml:"domain"`
	Branch   string `toml:"branch"`
}

// Rel returns the clone path relative to the workstation root.
func (r Ref) Rel() string { return RefDir + "/" + r.Category + "/" + r.Name }

// Path returns the clone's absolute path under root.
func (r Ref) Path(root string) string {
	return filepath.Join(root, RefDir, r.Category, r.Name)
}

// Cloned reports whether the reference has been cloned into refs/.
func (r Ref) Cloned(root string) bool { return hasGit(r.Path(root)) }

// Catalog holds the parsed platform.toml: [repo.*] entries, [ref.*] entries and
// [group] lists, with the document order a bare selection prints.
type Catalog struct {
	Repos     map[string]Repo
	RepoOrder []string
	Refs      map[string]Ref
	RefOrder  []string
	Groups    map[string][]string
	Hosts     map[string]Host
	HostOrder []string
}

// Host is one [host.*] entry: a machine this checkout runs on. The key is the
// machine's hostname, so `hostname` on that machine names the entry and an
// agent can ask which host it is instead of assuming every path is remote.
type Host struct {
	Name    string
	System  string   `toml:"system"`
	Role    string   `toml:"role"`
	Natives []string `toml:"natives"`
}

// Entries returns the [repo.*] entries in catalog document order.
func (c *Catalog) Entries() []Repo {
	out := make([]Repo, 0, len(c.RepoOrder))
	for _, name := range c.RepoOrder {
		out = append(out, c.Repos[name])
	}
	return out
}

// References returns the [ref.*] entries in catalog document order.
func (c *Catalog) References() []Ref {
	out := make([]Ref, 0, len(c.RefOrder))
	for _, name := range c.RefOrder {
		out = append(out, c.Refs[name])
	}
	return out
}

// RepoNames returns all cataloged repository names in sorted order.
func (c *Catalog) RepoNames() []string {
	names := make([]string, 0, len(c.Repos))
	for name := range c.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

type rawCatalog struct {
	Repo  map[string]Repo     `toml:"repo"`
	Ref   map[string]Ref      `toml:"ref"`
	Group map[string][]string `toml:"group"`
	Host  map[string]Host     `toml:"host"`
}

// LoadCatalog reads and validates [repo.*], [ref.*] and [group] from path.
//
// A repo with no [group.repos] declared gets one holding every entry, so
// GROUP=repos is always selectable.
func LoadCatalog(path string) (*Catalog, error) {
	var raw rawCatalog
	md, err := toml.DecodeFile(path, &raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	repoOrder := tableOrder(md, "repo")
	repos := make(map[string]Repo, len(raw.Repo))
	for name, repo := range raw.Repo {
		if repo.Class == "" {
			repo.Class = "live"
		}
		if !slices.Contains(ValidClasses, repo.Class) {
			return nil, fmt.Errorf("%s: invalid class %q (want one of %v)", name, repo.Class, ValidClasses)
		}
		repo.Name = name
		repo.Stack = slices.Clone(repo.Stack)
		repos[name] = repo
	}

	refOrder := tableOrder(md, "ref")
	refs := normalizeRefs(md, raw.Ref)

	groups := make(map[string][]string, len(raw.Group))
	for name, members := range raw.Group {
		groups[name] = slices.Clone(members)
	}
	if _, ok := groups["repos"]; !ok {
		groups["repos"] = slices.Clone(repoOrder)
	}

	return &Catalog{
		Repos:     repos,
		RepoOrder: repoOrder,
		Refs:      refs,
		RefOrder:  refOrder,
		Groups:    groups,
		Hosts:     normalizeHosts(raw.Host),
		HostOrder: tableOrder(md, "host"),
	}, nil
}

// normalizeHosts fills in each entry's name and keeps a nil slice nil.
func normalizeHosts(raw map[string]Host) map[string]Host {
	hosts := make(map[string]Host, len(raw))
	for name, host := range raw {
		host.Name = name
		host.Natives = slices.Clone(host.Natives)
		hosts[name] = host
	}
	return hosts
}

// LoadRefs reads only the [ref.*] table from path, in document order.
//
// A reference command never needs the [repo.*] table, so it does not fail on a
// repository entry the catalog reader would reject: reading the shelf is a
// smaller promise than reading the whole catalog.
func LoadRefs(path string) (map[string]Ref, []string, error) {
	var raw struct {
		Ref map[string]Ref `toml:"ref"`
	}
	md, err := toml.DecodeFile(path, &raw)
	if err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return normalizeRefs(md, raw.Ref), tableOrder(md, "ref"), nil
}

// normalizeRefs fills in each reference's name and its domain fallback: the
// category it was shelved under, else the uncategorised bucket.
func normalizeRefs(md toml.MetaData, raw map[string]Ref) map[string]Ref {
	shelf := make(map[string]Ref, len(raw))
	for name, ref := range raw {
		if ref.Domain == "" {
			ref.Domain = ref.Category
		}
		if ref.Domain == "" {
			ref.Domain = Uncategorised
		}
		ref.Name = name
		shelf[name] = ref
	}
	return shelf
}

// tableOrder returns the names of one platform.toml table in document order.
// toml.MetaData records every key in the order it appears in the file, which is
// the order a bare selection prints.
func tableOrder(md toml.MetaData, table string) []string {
	order := make([]string, 0, 8)
	seen := make(map[string]bool, 8)
	for _, key := range md.Keys() {
		if len(key) < 2 || key[0] != table || seen[key[1]] {
			continue
		}
		seen[key[1]] = true
		order = append(order, key[1])
	}
	return order
}

// Selection names the entries to act on: explicit names, or a group from platform.toml.
type Selection struct {
	Names []string
	Group string
}

// Select resolves sel against the catalog: a group's members, the named entries
// in the order given, or every entry in document order. Duplicate names collapse.
func (c *Catalog) Select(sel Selection) ([]Repo, error) {
	names := sel.Names
	if sel.Group != "" {
		if len(names) > 0 {
			return nil, errors.New("choose either GROUP or NAMES, not both")
		}
		members, ok := c.Groups[sel.Group]
		if !ok {
			return nil, fmt.Errorf("unknown group '%s'. known: %s", sel.Group, strings.Join(c.groupNames(), ", "))
		}
		names = members
	} else if len(names) == 0 {
		names = c.RepoOrder
	}

	chosen := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !seen[name] {
			seen[name] = true
			chosen = append(chosen, name)
		}
	}

	unknown := make([]string, 0)
	for _, name := range chosen {
		if _, ok := c.Repos[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("not in platform.toml: %s", strings.Join(unknown, ", "))
	}

	out := make([]Repo, 0, len(chosen))
	for _, name := range chosen {
		out = append(out, c.Repos[name])
	}
	return out, nil
}

func (c *Catalog) groupNames() []string {
	names := make([]string, 0, len(c.Groups))
	for name := range c.Groups {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// DomainRefs is one subject area's references, sorted by name.
type DomainRefs struct {
	Domain string
	Refs   []Ref
}

// RefsByDomain groups references by the subject area they are read for, domains
// sorted with the uncategorised bucket last, refs sorted by name inside a domain.
func (c *Catalog) RefsByDomain() []DomainRefs {
	grouped := make(map[string][]Ref, len(c.Refs))
	for _, ref := range c.References() {
		grouped[ref.Domain] = append(grouped[ref.Domain], ref)
	}

	domains := make([]string, 0, len(grouped))
	for domain := range grouped {
		if domain != Uncategorised {
			domains = append(domains, domain)
		}
	}
	sort.Strings(domains)
	if _, ok := grouped[Uncategorised]; ok {
		domains = append(domains, Uncategorised)
	}

	out := make([]DomainRefs, 0, len(domains))
	for _, domain := range domains {
		refs := grouped[domain]
		sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
		out = append(out, DomainRefs{Domain: domain, Refs: refs})
	}
	return out
}

// hasGit reports whether path holds a nested clone (.git is a directory, or a
// file for a worktree/submodule checkout).
func hasGit(path string) bool {
	_, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil
}
