package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/api/habitat"
)

// Client calls pear's public XRPC endpoints with a group-session token.
type Client struct {
	Base  string // pear origin, e.g. "https://pear.local.habitat.network"
	Token string // group-session access token (Bearer)
	HTTP  *http.Client
}

// XRPCError is an error response from an XRPC endpoint.
type XRPCError struct {
	Status  int
	Name    string
	Message string
}

func (e *XRPCError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%d %s", e.Status, e.Name)
	}
	return fmt.Sprintf("%d %s: %s", e.Status, e.Name, e.Message)
}

// errSpaceNotFound is the error name pear gives for a space that does not
// exist.
const errSpaceNotFound = "SpaceNotFound"

func isXRPCError(err error, name string) bool {
	var xerr *XRPCError
	return errors.As(err, &xerr) && xerr.Name == name
}

func (c *Client) query(ctx context.Context, nsid string, params url.Values, out any) error {
	u := c.Base + "/xrpc/" + nsid
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return err
	}
	return c.do(req, nsid, out)
}

func (c *Client) procedure(ctx context.Context, nsid string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, c.Base+"/xrpc/"+nsid, bytes.NewReader(body),
	)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, nsid, out)
}

func (c *Client) do(req *http.Request, nsid string, out any) error {
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", nsid, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%s: %w", nsid, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		xerr := &XRPCError{Status: resp.StatusCode}
		var parsed struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &parsed) == nil {
			xerr.Name, xerr.Message = parsed.Error, parsed.Message
		}
		if xerr.Name == "" {
			xerr.Name = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("%s: %w", nsid, xerr)
	}
	if out == nil || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s: decoding the response: %w", nsid, err)
	}
	return nil
}

// GetSpace returns the $type of a space's policy. found is false when the
// space does not exist.
func (c *Client) GetSpace(
	ctx context.Context,
	space string,
) (policyType string, found bool, err error) {
	var out struct {
		Policy struct {
			Type string `json:"$type"`
		} `json:"policy"`
	}
	err = c.query(ctx, "com.atproto.space.getSpace", url.Values{"space": {space}}, &out)
	if isXRPCError(err, errSpaceNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return out.Policy.Type, true, nil
}

// CreateSpace creates a space under the token's subject with a fixed key and
// a policy of the given type.
func (c *Client) CreateSpace(ctx context.Context, spaceType, skey, policyType string) error {
	return c.procedure(ctx, "com.atproto.space.createSpace",
		comatproto.ComAtprotoSpaceCreateSpaceInput{
			SpaceType: spaceType,
			Skey:      skey,
			Policy:    map[string]string{"$type": policyType},
		}, nil)
}

// Member is one entry of a member space's member list.
type Member struct {
	DID   string
	Read  bool
	Write bool
}

// ListMembers returns a member space's whole member list.
func (c *Client) ListMembers(ctx context.Context, space string) ([]Member, error) {
	var members []Member
	cursor := ""
	for {
		params := url.Values{"space": {space}}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		var out comatproto.ComAtprotoMemberspaceListMembersOutput
		if err := c.query(ctx, "com.atproto.memberspace.listMembers", params, &out); err != nil {
			return nil, err
		}
		for _, m := range out.Members {
			members = append(members, Member{DID: m.Did, Read: m.Read, Write: m.Write})
		}
		if out.Cursor == "" || out.Cursor == cursor {
			return members, nil
		}
		cursor = out.Cursor
	}
}

// PutMembers adds or updates members. Pear accepts at most 100 per call.
func (c *Client) PutMembers(ctx context.Context, space string, members []Member) error {
	in := comatproto.ComAtprotoMemberspacePutMembersInput{Space: space}
	for _, m := range members {
		in.Members = append(in.Members, comatproto.ComAtprotoMemberspaceDefsMember{
			Did: m.DID, Read: m.Read, Write: m.Write,
		})
	}
	return c.procedure(ctx, "com.atproto.memberspace.putMembers", in, nil)
}

// Relation is one relation record governing a space. SubjectRole is empty
// for a user relation, whose Subject is a DID; otherwise Subject is a space
// URI.
type Relation struct {
	Subject     string
	SubjectRole string
	Role        string
}

// ListRelations returns the user and space relations stored in a space.
func (c *Client) ListRelations(ctx context.Context, space string) ([]Relation, error) {
	var out struct {
		Relations []struct {
			Type        string `json:"$type"`
			Subject     string `json:"subject"`
			SubjectRole string `json:"subjectRole"`
			Relation    string `json:"relation"`
		} `json:"relations"`
	}
	err := c.query(ctx, "network.habitat.relationship.listRelations",
		url.Values{"space": {space}}, &out)
	if err != nil {
		return nil, err
	}
	relations := make([]Relation, 0, len(out.Relations))
	for _, r := range out.Relations {
		rel := Relation{Subject: r.Subject, Role: r.Relation}
		if strings.HasSuffix(r.Type, "#spaceRelationView") {
			rel.SubjectRole = r.SubjectRole
		}
		relations = append(relations, rel)
	}
	return relations, nil
}

// SetUserRelation gives a person a role on a space, replacing any role they
// held.
func (c *Client) SetUserRelation(ctx context.Context, space, did, role string) error {
	return c.procedure(ctx, "network.habitat.relationship.setUserRelation",
		habitat.NetworkHabitatRelationshipSetUserRelationInput{
			Space: space, Subject: did, Relation: role,
		}, nil)
}

// SetSpaceRelation gives everyone holding subjectRole on the subject space a
// role on a space.
func (c *Client) SetSpaceRelation(
	ctx context.Context,
	space, subject, subjectRole, role string,
) error {
	return c.procedure(ctx, "network.habitat.relationship.setSpaceRelation",
		habitat.NetworkHabitatRelationshipSetSpaceRelationInput{
			Space: space, Subject: subject, SubjectRole: subjectRole, Relation: role,
		}, nil)
}

// CheckUserRelation reports whether a person holds a role on a space,
// directly or through another space.
func (c *Client) CheckUserRelation(ctx context.Context, space, did, role string) (bool, error) {
	var out habitat.NetworkHabitatRelationshipCheckUserRelationOutput
	err := c.query(ctx, "network.habitat.relationship.checkUserRelation",
		url.Values{"space": {space}, "subject": {did}, "relation": {role}}, &out)
	return out.Allowed, err
}

// ListRecords returns the values of every record of one collection that repo
// wrote in a space, by record key.
func (c *Client) ListRecords(
	ctx context.Context,
	space, repo, collection string,
) (map[string]any, error) {
	records := map[string]any{}
	cursor := ""
	for {
		params := url.Values{
			"space": {space}, "repo": {repo}, "collection": {collection}, "limit": {"100"},
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		var out comatproto.ComAtprotoSpaceListRecordsOutput
		if err := c.query(ctx, "com.atproto.space.listRecords", params, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Records {
			records[r.Rkey] = r.Value
		}
		if out.Cursor == "" || out.Cursor == cursor {
			return records, nil
		}
		cursor = out.Cursor
	}
}

// RecordWrite is one create or update in an ApplyWrites call.
type RecordWrite struct {
	Update     bool // false: create
	Collection string
	RKey       string
	Value      map[string]any
}

// ApplyWrites creates and updates records in a space as repo, in one call.
func (c *Client) ApplyWrites(ctx context.Context, space, repo string, writes []RecordWrite) error {
	// Validate is left false: pear refuses validate: true.
	in := comatproto.ComAtprotoSpaceApplyWritesInput{Space: space, Repo: repo}
	for _, w := range writes {
		if w.Update {
			in.Writes = append(in.Writes, comatproto.ComAtprotoSpaceApplyWritesUpdate{
				Collection: w.Collection, Rkey: w.RKey, Value: w.Value,
			})
		} else {
			in.Writes = append(in.Writes, comatproto.ComAtprotoSpaceApplyWritesCreate{
				Collection: w.Collection, Rkey: w.RKey, Value: w.Value,
			})
		}
	}
	return c.procedure(ctx, "com.atproto.space.applyWrites", in, nil)
}

// ResolveHandle asks pear for the DID behind a handle.
func (c *Client) ResolveHandle(ctx context.Context, handle string) (string, error) {
	var out struct {
		Did string `json:"did"`
	}
	err := c.query(ctx, "com.atproto.identity.resolveHandle", url.Values{"handle": {handle}}, &out)
	if err != nil {
		return "", err
	}
	if out.Did == "" {
		return "", fmt.Errorf("pear returned no DID for handle %q", handle)
	}
	return out.Did, nil
}
