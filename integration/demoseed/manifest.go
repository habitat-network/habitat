package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.yaml.in/yaml/v3"
)

// Role is a relation-space role the seeder grants.
type Role string

const (
	RoleReader  Role = "reader"
	RoleWriter  Role = "writer"
	RoleManager Role = "manager"
)

// emailDomain is the only domain the dataset may use. x@acme.com is the
// local test identity x.test.
const emailDomain = "acme.com"

// Manifest is the hand-authored dataset: who is on which team, who is in
// which channel, which teams can open which drive or project, and which
// source documents go where. Document paths are relative to the benchmark's
// generated_data/sources directory.
type Manifest struct {
	Teams  []Team    `yaml:"teams"`
	Slack  []Channel `yaml:"slack"`
	GDrive []Drive   `yaml:"gdrive"`
	Jira   []Project `yaml:"jira"`
}

// Team is a directory group. Leads become managers of the team's space,
// members readers.
type Team struct {
	ID      string   `yaml:"id"`
	Name    string   `yaml:"name"`
	Leads   []string `yaml:"leads"`
	Members []string `yaml:"members"`
}

// Channel is a Slack channel. Members may be empty only for a public
// channel, which then lists everyone the manifest mentions.
type Channel struct {
	ID      string   `yaml:"id"`
	Name    string   `yaml:"name"`
	Private bool     `yaml:"private"`
	Members []string `yaml:"members"`
	Threads []string `yaml:"threads"`
}

// Grant gives everyone on a team a role on a drive or project.
type Grant struct {
	Team string `yaml:"team"`
	Role Role   `yaml:"role"`
}

// Share gives one person or one team a role on a single file. Exactly one of
// User and Team is set.
type Share struct {
	User string `yaml:"user"`
	Team string `yaml:"team"`
	Role Role   `yaml:"role"`
}

// Drive is a Google shared drive.
type Drive struct {
	ID     string  `yaml:"id"`
	Name   string  `yaml:"name"`
	Grants []Grant `yaml:"grants"`
	Files  []File  `yaml:"files"`
}

// File is one file in a drive. A file with Shares gets a space of its own.
type File struct {
	ID     string  `yaml:"id"`
	Path   string  `yaml:"path"`
	Shares []Share `yaml:"shares"`
}

// Project is a Jira project. Key is the project key that prefixes its issue
// keys, like "INT".
type Project struct {
	Key    string   `yaml:"key"`
	Name   string   `yaml:"name"`
	Grants []Grant  `yaml:"grants"`
	Issues []string `yaml:"issues"`
}

// Load reads and validates a manifest file.
func Load(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// Parse reads and validates a manifest. Unknown YAML keys are errors, so a
// misspelled field is not silently ignored.
func Parse(data []byte) (*Manifest, error) {
	var m Manifest
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// DocumentPaths returns the path of every document the manifest names, in
// manifest order.
func (m *Manifest) DocumentPaths() []string {
	var paths []string
	for _, c := range m.Slack {
		paths = append(paths, c.Threads...)
	}
	for _, d := range m.GDrive {
		for _, f := range d.Files {
			paths = append(paths, f.Path)
		}
	}
	for _, p := range m.Jira {
		paths = append(paths, p.Issues...)
	}
	return paths
}

var emailLocalPart = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// DIDForEmail maps a dataset email to the DID of the local test identity:
// "x@acme.com" is "did:web:x.test".
func DIDForEmail(email string) (string, error) {
	local, domain, ok := strings.Cut(email, "@")
	if !ok {
		return "", fmt.Errorf("%q is not an email address", email)
	}
	if domain != emailDomain {
		return "", fmt.Errorf("email %q: only @%s addresses are supported", email, emailDomain)
	}
	if !emailLocalPart.MatchString(local) {
		return "", fmt.Errorf(
			"email %q: the part before @%s must be lower-case letters, digits and hyphens",
			email, emailDomain,
		)
	}
	return "did:web:" + local + ".test", nil
}

// AllUsers returns every email the manifest mentions, sorted and
// deduplicated.
func (m *Manifest) AllUsers() []string {
	seen := map[string]bool{}
	add := func(emails ...string) {
		for _, e := range emails {
			if e != "" {
				seen[e] = true
			}
		}
	}
	for _, t := range m.Teams {
		add(t.Leads...)
		add(t.Members...)
	}
	for _, c := range m.Slack {
		add(c.Members...)
	}
	for _, d := range m.GDrive {
		for _, f := range d.Files {
			for _, s := range f.Shares {
				add(s.User)
			}
		}
	}
	out := make([]string, 0, len(seen))
	for e := range seen {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

// Validate reports every problem in the manifest, joined into one error.
func (m *Manifest) Validate() error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}
	// key checks an id that becomes a space or record key, and that it is
	// used once within its kind.
	key := func(seen map[string]bool, kind, id string) {
		if _, err := syntax.ParseRecordKey(id); err != nil {
			fail("%s id %q is not a valid record key", kind, id)
		}
		if seen[id] {
			fail("duplicate %s id %q", kind, id)
		}
		seen[id] = true
	}
	emails := func(where string, list []string) {
		for _, e := range list {
			if _, err := DIDForEmail(e); err != nil {
				fail("%s: %w", where, err)
			}
		}
	}
	role := func(where string, r Role) {
		switch r {
		case RoleReader, RoleWriter, RoleManager:
		default:
			fail("%s: unknown role %q", where, string(r))
		}
	}

	teams := map[string]bool{}
	for _, t := range m.Teams {
		key(teams, "team", t.ID)
		where := fmt.Sprintf("team %q", t.ID)
		emails(where, t.Leads)
		emails(where, t.Members)
	}
	team := func(where, id string) {
		if !teams[id] {
			fail("%s: unknown team %q", where, id)
		}
	}
	grants := func(where string, list []Grant) {
		for _, g := range list {
			team(where, g.Team)
			role(where, g.Role)
		}
	}

	channels := map[string]bool{}
	for _, c := range m.Slack {
		key(channels, "channel", c.ID)
		emails(fmt.Sprintf("channel %q", c.ID), c.Members)
		if c.Private && len(c.Members) == 0 {
			fail("private channel %q has no members", c.ID)
		}
	}

	drives, files := map[string]bool{}, map[string]bool{}
	for _, d := range m.GDrive {
		key(drives, "drive", d.ID)
		grants(fmt.Sprintf("drive %q", d.ID), d.Grants)
		for _, f := range d.Files {
			key(files, "file", f.ID)
			if f.Path == "" {
				fail("file %q has no path", f.ID)
			}
			where := fmt.Sprintf("file %q", f.ID)
			for _, s := range f.Shares {
				role(where, s.Role)
				switch {
				case (s.User == "") == (s.Team == ""):
					fail("%s: a share names exactly one of user or team", where)
				case s.User != "":
					emails(where, []string{s.User})
				default:
					team(where, s.Team)
				}
			}
		}
	}

	projects := map[string]bool{}
	for _, p := range m.Jira {
		key(projects, "project", p.Key)
		grants(fmt.Sprintf("project %q", p.Key), p.Grants)
	}
	return errors.Join(errs...)
}
