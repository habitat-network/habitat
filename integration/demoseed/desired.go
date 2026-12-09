package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// The five space types the seeder creates.
const (
	TypeTeam       = "network.habitat.demo.team"
	TypeChannel    = "network.habitat.demo.slack.channel"
	TypeDrive      = "network.habitat.demo.gdrive.drive"
	TypeSharedFile = "network.habitat.demo.gdrive.sharedFile"
	TypeProject    = "network.habitat.demo.jira.project"
)

// SpaceTypes lists the five space types, in the order spaces are created.
var SpaceTypes = []string{TypeTeam, TypeChannel, TypeDrive, TypeSharedFile, TypeProject}

const infoRKey = "self"

// SpaceRef names a space under the org by its type and key.
type SpaceRef struct{ Type, SKey string }

// URI is the space's at:// URI under the org that owns it.
func (r SpaceRef) URI(orgDID string) string {
	return "at://" + orgDID + "/space/" + r.Type + "/" + r.SKey
}

func (r SpaceRef) String() string { return r.Type + "/" + r.SKey }

// UserRelation gives one person a role on the space that holds it.
type UserRelation struct {
	DID  string
	Role Role
}

// SpaceRelation gives everyone holding SubjectRole on Subject the role Role
// on the space that holds it.
type SpaceRelation struct {
	Subject     SpaceRef
	SubjectRole Role
	Role        Role
}

// Space is one space the org should have, with who can open it and what it
// holds.
type Space struct {
	Ref            SpaceRef
	MemberSpace    bool     // true: memberspace policy; false: relationspace
	Members        []string // DIDs; MemberSpace only
	UserRelations  []UserRelation
	SpaceRelations []SpaceRelation
	Records        []Record
}

// Desired is everything the seeder wants the org to have: teams first, then
// channels, drives, shared files and projects, so a space a relation points
// at is created before the space that points at it.
type Desired struct{ Spaces []Space }

// Build turns the manifest and the documents it names (read from sourcesDir)
// into the desired state. It reports every problem it finds.
func Build(m *Manifest, sourcesDir string) (*Desired, error) {
	b := builder{sourcesDir: sourcesDir}
	var teams, channels, drives, shared, projects []Space
	for _, t := range m.Teams {
		teams = append(teams, b.team(t))
	}
	for _, c := range m.Slack {
		channels = append(channels, b.channel(m, c))
	}
	for _, d := range m.GDrive {
		drive, files := b.drive(d)
		drives = append(drives, drive)
		shared = append(shared, files...)
	}
	for _, p := range m.Jira {
		projects = append(projects, b.project(p))
	}
	if err := errors.Join(b.errs...); err != nil {
		return nil, err
	}
	var d Desired
	for _, group := range [][]Space{teams, channels, drives, shared, projects} {
		d.Spaces = append(d.Spaces, group...)
	}
	return &d, nil
}

type builder struct {
	sourcesDir string
	errs       []error
}

func (b *builder) fail(format string, args ...any) {
	b.errs = append(b.errs, fmt.Errorf(format, args...))
}

func (b *builder) file(path string) string {
	return filepath.Join(b.sourcesDir, filepath.FromSlash(path))
}

// did maps an email to its DID. Validate has already rejected bad emails, so
// a failure here means Build was given an unvalidated manifest.
func (b *builder) did(email string) string {
	did, err := DIDForEmail(email)
	if err != nil {
		b.errs = append(b.errs, err)
	}
	return did
}

func (b *builder) dids(emails []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range emails {
		if did := b.did(e); !seen[did] {
			seen[did] = true
			out = append(out, did)
		}
	}
	sort.Strings(out)
	return out
}

func infoRecord(spaceType string, fields map[string]any) Record {
	collection := spaceType + ".info"
	value := map[string]any{"$type": collection}
	for k, v := range fields {
		value[k] = v
	}
	return Record{Collection: collection, RKey: infoRKey, Value: value}
}

func (b *builder) team(t Team) Space {
	roles := map[string]Role{}
	for _, did := range b.dids(t.Members) {
		roles[did] = RoleReader
	}
	for _, did := range b.dids(t.Leads) {
		roles[did] = RoleManager
	}
	s := Space{
		Ref:     SpaceRef{TypeTeam, t.ID},
		Records: []Record{infoRecord(TypeTeam, map[string]any{"name": t.Name})},
	}
	for did, role := range roles {
		s.UserRelations = append(s.UserRelations, UserRelation{did, role})
	}
	sort.Slice(s.UserRelations, func(i, j int) bool {
		return s.UserRelations[i].DID < s.UserRelations[j].DID
	})
	return s
}

func (b *builder) channel(m *Manifest, c Channel) Space {
	members := c.Members
	if !c.Private && len(members) == 0 {
		members = m.AllUsers()
	}
	s := Space{
		Ref:         SpaceRef{TypeChannel, c.ID},
		MemberSpace: true,
		Members:     b.dids(members),
		Records: []Record{infoRecord(TypeChannel, map[string]any{
			"name":      c.Name,
			"isPrivate": c.Private,
		})},
	}
	seen := recordFiles{}
	for _, path := range c.Threads {
		r, err := ThreadRecord(b.file(path))
		b.add(&s, seen, r, path, err)
	}
	return s
}

func (b *builder) drive(d Drive) (Space, []Space) {
	ref := SpaceRef{TypeDrive, d.ID}
	s := Space{
		Ref:            ref,
		SpaceRelations: b.grants(ref, d.Grants),
		Records:        []Record{infoRecord(TypeDrive, map[string]any{"name": d.Name})},
	}
	seen := recordFiles{}
	var shared []Space
	for _, f := range d.Files {
		r, err := FileRecord(b.file(f.Path), f.ID)
		if len(f.Shares) == 0 {
			b.add(&s, seen, r, f.Path, err)
			continue
		}
		fs := b.sharedFile(ref, f)
		b.add(&fs, recordFiles{}, r, f.Path, err)
		shared = append(shared, fs)
	}
	return s, shared
}

// sharedFile is the space of a file whose sharing differs from its drive's:
// it inherits each role from the drive and adds the file's own shares.
func (b *builder) sharedFile(drive SpaceRef, f File) Space {
	ref := SpaceRef{TypeSharedFile, f.ID}
	s := Space{Ref: ref}
	for _, role := range []Role{RoleReader, RoleWriter, RoleManager} {
		s.SpaceRelations = append(s.SpaceRelations, SpaceRelation{drive, role, role})
	}
	var teams []Grant
	users := map[string]bool{}
	for _, share := range f.Shares {
		if share.User == "" {
			teams = append(teams, Grant{Team: share.Team, Role: share.Role})
			continue
		}
		did := b.did(share.User)
		if users[did] {
			b.fail("%q is shared with %s more than once", ref, share.User)
		}
		users[did] = true
		s.UserRelations = append(s.UserRelations, UserRelation{did, share.Role})
	}
	sort.Slice(s.UserRelations, func(i, j int) bool {
		return s.UserRelations[i].DID < s.UserRelations[j].DID
	})
	s.SpaceRelations = append(s.SpaceRelations, b.grants(ref, teams)...)
	return s
}

func (b *builder) project(p Project) Space {
	ref := SpaceRef{TypeProject, p.Key}
	s := Space{
		Ref:            ref,
		SpaceRelations: b.grants(ref, p.Grants),
		Records: []Record{infoRecord(TypeProject, map[string]any{
			"name":       p.Name,
			"projectKey": p.Key,
		})},
	}
	seen := recordFiles{}
	for _, path := range p.Issues {
		r, err := IssueRecord(b.file(path))
		if err == nil {
			if prefix, _, _ := strings.Cut(r.RKey, "-"); prefix != p.Key {
				err = fmt.Errorf("%s: issue %q does not belong to project %q", path, r.RKey, p.Key)
			}
		}
		b.add(&s, seen, r, path, err)
	}
	return s
}

// grants gives each granted team's members (everyone who is at least a
// reader of the team space, leads included) the granted role. A team may be
// granted once per space: two grants would overwrite each other on every
// run.
func (b *builder) grants(space SpaceRef, grants []Grant) []SpaceRelation {
	seen := map[string]bool{}
	var out []SpaceRelation
	for _, g := range grants {
		if seen[g.Team] {
			b.fail("%q grants team %q more than once", space, g.Team)
			continue
		}
		seen[g.Team] = true
		out = append(out, SpaceRelation{SpaceRef{TypeTeam, g.Team}, RoleReader, g.Role})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject.SKey < out[j].Subject.SKey })
	return out
}

// recordFiles remembers which document produced each record key in a space.
type recordFiles map[string]string

// add appends a document's record to its space, unless reading it failed or
// another document in the space already has its key.
func (b *builder) add(s *Space, seen recordFiles, r Record, path string, err error) {
	if err != nil {
		b.errs = append(b.errs, err)
		return
	}
	id := r.Collection + "/" + r.RKey
	if other, ok := seen[id]; ok {
		b.fail("duplicate record key %q in %q: %s and %s", r.RKey, s.Ref, other, path)
		return
	}
	seen[id] = path
	s.Records = append(s.Records, r)
}
