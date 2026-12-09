package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
)

// The policy types the seeder creates spaces with.
const (
	PolicyMemberSpace   = "com.atproto.memberspace.policy"
	PolicyRelationSpace = "network.habitat.relationspace.policy"
)

// maxMembersPerCall is pear's limit on one putMembers call.
const maxMembersPerCall = 100

// Summary counts what a run found and what it wrote.
type Summary struct {
	SpacesCreated, SpacesExisting  int
	MembersAdded, RelationsSet     int
	RecordsCreated, RecordsUpdated int
	RecordsUnchanged               int
}

// Writes is the number of things the run changed. It is zero for a run
// against an org that already holds everything.
func (s Summary) Writes() int {
	return s.SpacesCreated + s.MembersAdded + s.RelationsSet + s.RecordsCreated + s.RecordsUpdated
}

func (s Space) policy() string {
	if s.MemberSpace {
		return PolicyMemberSpace
	}
	return PolicyRelationSpace
}

// Apply reads what the org already has and writes only what differs from d.
// It never deletes: members, relations and records the manifest does not
// name are left alone. It logs one line per space.
func Apply(
	ctx context.Context,
	c *Client,
	orgDID string,
	d *Desired,
	log io.Writer,
) (Summary, error) {
	var sum Summary

	// Look at every space before writing to any, so a space that exists
	// with the wrong kind of policy stops the run with nothing changed.
	exists := make([]bool, len(d.Spaces))
	for i, s := range d.Spaces {
		policy, found, err := c.GetSpace(ctx, s.Ref.URI(orgDID))
		if err != nil {
			return sum, fmt.Errorf("%s: %w", s.Ref, err)
		}
		if found && policy != s.policy() {
			return sum, fmt.Errorf(
				"%s already exists with policy %q, but the seeder needs %q; "+
					"nothing was written",
				s.Ref, policy, s.policy(),
			)
		}
		exists[i] = found
	}

	for i, s := range d.Spaces {
		before := sum
		uri := s.Ref.URI(orgDID)
		state := "present"
		if !exists[i] {
			err := c.CreateSpace(ctx, s.Ref.Type, s.Ref.SKey, s.policy())
			switch {
			case isXRPCError(err, "SpaceAlreadyExists"):
				// It was there after all: created since we looked, or pear
				// would not show it to this session (which it also reports
				// as not found). Its policy has not been checked yet.
				if err := checkExisting(ctx, c, orgDID, s); err != nil {
					return sum, err
				}
			case err != nil:
				return sum, fmt.Errorf("%s: %w", s.Ref, err)
			default:
				state = "created"
			}
		}
		if state == "created" {
			sum.SpacesCreated++
		} else {
			sum.SpacesExisting++
		}
		if err := applyMembers(ctx, c, uri, s, &sum); err != nil {
			return sum, fmt.Errorf("%s: %w", s.Ref, err)
		}
		if err := applyRelations(ctx, c, orgDID, uri, s, &sum); err != nil {
			return sum, fmt.Errorf("%s: %w", s.Ref, err)
		}
		if err := applyRecords(ctx, c, orgDID, uri, s, &sum); err != nil {
			return sum, fmt.Errorf("%s: %w", s.Ref, err)
		}
		_, _ = fmt.Fprintf(
			log,
			"%s %s: %d members added, %d relations set, records: %d created, %d updated, %d unchanged\n",
			state,
			s.Ref,
			sum.MembersAdded-before.MembersAdded,
			sum.RelationsSet-before.RelationsSet,
			sum.RecordsCreated-before.RecordsCreated,
			sum.RecordsUpdated-before.RecordsUpdated,
			sum.RecordsUnchanged-before.RecordsUnchanged,
		)
	}
	return sum, nil
}

// checkExisting makes sure a space that turned out to exist can be read and
// has the policy the seeder needs, before anything is written into it.
func checkExisting(ctx context.Context, c *Client, orgDID string, s Space) error {
	policy, found, err := c.GetSpace(ctx, s.Ref.URI(orgDID))
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", s.Ref, err)
	case !found:
		return fmt.Errorf(
			"%s already exists, but this session cannot read it; "+
				"approve as an admin of the org", s.Ref)
	case policy != s.policy():
		return fmt.Errorf("%s already exists with policy %q, but the seeder needs %q",
			s.Ref, policy, s.policy())
	}
	return nil
}

// applyMembers adds the members who are missing or lack read or write
// access, at most 100 per call.
func applyMembers(ctx context.Context, c *Client, uri string, s Space, sum *Summary) error {
	if !s.MemberSpace {
		return nil
	}
	current, err := c.ListMembers(ctx, uri)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, m := range current {
		have[m.DID] = m.Read && m.Write
	}
	var missing []Member
	for _, did := range s.Members {
		if !have[did] {
			missing = append(missing, Member{DID: did, Read: true, Write: true})
		}
	}
	for len(missing) > 0 {
		n := min(len(missing), maxMembersPerCall)
		if err := c.PutMembers(ctx, uri, missing[:n]); err != nil {
			return err
		}
		sum.MembersAdded += n
		missing = missing[n:]
	}
	return nil
}

// applyRelations sets the relations that are absent or hold another role.
// Setting one that is already right would still rewrite its record, so
// those are skipped.
func applyRelations(
	ctx context.Context,
	c *Client,
	orgDID, uri string,
	s Space,
	sum *Summary,
) error {
	if len(s.UserRelations) == 0 && len(s.SpaceRelations) == 0 {
		return nil
	}
	current, err := c.ListRelations(ctx, uri)
	if err != nil {
		return err
	}
	type key struct{ subject, subjectRole string }
	have := map[key]string{}
	for _, r := range current {
		subject := r.Subject
		if r.SubjectRole != "" {
			subject = canonicalSpaceURI(subject)
		}
		have[key{subject, r.SubjectRole}] = r.Role
	}
	for _, r := range s.UserRelations {
		if have[key{r.DID, ""}] == string(r.Role) {
			continue
		}
		if err := c.SetUserRelation(ctx, uri, r.DID, string(r.Role)); err != nil {
			return err
		}
		sum.RelationsSet++
	}
	for _, r := range s.SpaceRelations {
		subject := r.Subject.URI(orgDID)
		if have[key{subject, string(r.SubjectRole)}] == string(r.Role) {
			continue
		}
		err := c.SetSpaceRelation(ctx, uri, subject, string(r.SubjectRole), string(r.Role))
		if err != nil {
			return err
		}
		sum.RelationsSet++
	}
	return nil
}

// canonicalSpaceURI rewrites the "at:space/<did>/<type>/<skey>" form of a
// space URI, which pear also uses in responses, to the
// "at://<did>/space/<type>/<skey>" form SpaceRef.URI produces.
func canonicalSpaceURI(uri string) string {
	rest, ok := strings.CutPrefix(uri, "at:space/")
	if !ok {
		return uri
	}
	did, tail, ok := strings.Cut(rest, "/")
	if !ok {
		return uri
	}
	return "at://" + did + "/space/" + tail
}

// applyRecords creates the records the space lacks and updates the ones
// whose stored value differs, in one applyWrites call. It makes no call when
// nothing differs.
func applyRecords(ctx context.Context, c *Client, orgDID, uri string, s Space, sum *Summary) error {
	stored := map[string]map[string]any{} // collection -> rkey -> value
	var writes []RecordWrite
	created, updated, unchanged := 0, 0, 0
	for _, r := range s.Records {
		if _, ok := stored[r.Collection]; !ok {
			records, err := c.ListRecords(ctx, uri, orgDID, r.Collection)
			if err != nil {
				return err
			}
			stored[r.Collection] = records
		}
		want, err := jsonRoundTrip(r.Value)
		if err != nil {
			return fmt.Errorf("record %s/%s: %w", r.Collection, r.RKey, err)
		}
		got, ok := stored[r.Collection][r.RKey]
		switch {
		case !ok:
			created++
		case reflect.DeepEqual(got, want):
			unchanged++
			continue
		default:
			updated++
		}
		writes = append(writes, RecordWrite{
			Update: ok, Collection: r.Collection, RKey: r.RKey, Value: r.Value,
		})
	}
	sum.RecordsUnchanged += unchanged
	if len(writes) == 0 {
		return nil
	}
	if err := c.ApplyWrites(ctx, uri, orgDID, writes); err != nil {
		return err
	}
	sum.RecordsCreated += created
	sum.RecordsUpdated += updated
	return nil
}

// jsonRoundTrip returns v as it looks after being encoded and decoded as
// JSON, which is how stored values come back from pear.
func jsonRoundTrip(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}
