package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Method is how the group came to believe a link: the link record's
// attestation method.
type Method string

// The attestation methods this phase indexes. A link record with any other
// method, admin included, is ignored.
const (
	MethodOIDC   Method = "oidc"
	MethodOAuth  Method = "oauth"
	MethodDomain Method = "domain"
)

func (m Method) indexed() bool {
	return m == MethodOIDC || m == MethodOAuth || m == MethodDomain
}

// Limits of a principal's fields, from the link lexicon.
const (
	maxEmailLen   = 320
	maxSourceLen  = 64
	maxExternalID = 1024
)

var (
	// ErrInvalidPrincipal is returned for a principal that is not a valid
	// email, or an account without its source or id.
	ErrInvalidPrincipal = errors.New("invalid principal")
	// ErrInvalidLink is returned for a link the identity index would not
	// take.
	ErrInvalidLink = errors.New("invalid identity link")
)

// Link is the group's attestation that an external identity belongs to one
// of its accounts. It is stored as a network.habitat.identity.link record in
// the group's identity space.
type Link struct {
	Group     syntax.DID
	Principal Principal
	Subject   syntax.DID
	Method    Method
	// Issuer is who vouched for the identity, such as the OIDC issuer; may
	// be empty.
	Issuer string
	At     time.Time
}

// LinkRow is the index of one link record: the identity_links table, which
// the [Observer] keeps in step with the group's link records. There is one
// row per principal of a group, keyed by the record's key.
type LinkRow struct {
	Group syntax.DID       `gorm:"primaryKey;uniqueIndex:identity_links_principal,priority:1;index:identity_links_subject,priority:1"`
	Rkey  syntax.RecordKey `gorm:"primaryKey"`
	// Kind, Source and Value are the normalized principal.
	Kind   string     `gorm:"not null;uniqueIndex:identity_links_principal,priority:2"`
	Source string     `gorm:"not null;default:'';uniqueIndex:identity_links_principal,priority:3"`
	Value  string     `gorm:"not null;uniqueIndex:identity_links_principal,priority:4"`
	DID    syntax.DID `gorm:"column:did;not null;index:identity_links_subject,priority:2"`
	Method Method     `gorm:"not null"`
	Issuer string     `gorm:"not null;default:''"`
	At     time.Time  `gorm:"not null"`
}

// TableName implements gorm's Tabler.
func (LinkRow) TableName() string { return "identity_links" }

// Principal returns the principal the row links.
func (r LinkRow) Principal() Principal {
	return Principal{Kind: r.Kind, Source: r.Source, Value: r.Value}
}

// LinkKey is the record key of p's link: lowercase unpadded base32 of
// sha256(p.String()). p must be normalized ([NormalizePrincipal]), so that
// one identity has one key.
func LinkKey(p Principal) syntax.RecordKey {
	sum := sha256.Sum256([]byte(p.String()))
	return syntax.RecordKey(strings.ToLower(skeyEncoding.EncodeToString(sum[:])))
}

// NormalizePrincipal returns p in the one form a link is keyed by: an email
// lowercased and parsed by [emaildomain.ParseEmail], with no source; an
// account with its source and id as given, both required, and a source
// without ":", so that no two principals share a [Principal.String].
func NormalizePrincipal(p Principal) (Principal, error) {
	switch p.Kind {
	case PrincipalEmail:
		if p.Source != "" {
			return Principal{}, fmt.Errorf("%w: email with a source", ErrInvalidPrincipal)
		}
		if len(p.Value) > maxEmailLen {
			return Principal{}, fmt.Errorf("%w: email too long", ErrInvalidPrincipal)
		}
		email, err := emaildomain.ParseEmail(p.Value)
		if err != nil {
			return Principal{}, fmt.Errorf("%w: %w", ErrInvalidPrincipal, err)
		}
		return Principal{Kind: PrincipalEmail, Value: string(email)}, nil
	case PrincipalAccount:
		switch {
		case p.Source == "" || p.Value == "":
			return Principal{}, fmt.Errorf("%w: account needs a source and an id",
				ErrInvalidPrincipal)
		case strings.Contains(p.Source, ":"):
			return Principal{}, fmt.Errorf("%w: source %q has a colon",
				ErrInvalidPrincipal, p.Source)
		case len(p.Source) > maxSourceLen || len(p.Value) > maxExternalID:
			return Principal{}, fmt.Errorf("%w: account too long", ErrInvalidPrincipal)
		}
		return p, nil
	default:
		return Principal{}, fmt.Errorf("%w: kind %q", ErrInvalidPrincipal, p.Kind)
	}
}

// linkRecord is a network.habitat.identity.link record. The generated type
// leaves identity and attestation untyped.
type linkRecord struct {
	Type        string          `json:"$type"`
	Subject     string          `json:"subject"`
	Identity    linkIdentity    `json:"identity"`
	Attestation linkAttestation `json:"attestation"`
}

type linkIdentity struct {
	Kind       string `json:"kind"`
	Value      string `json:"value,omitempty"`
	Source     string `json:"source,omitempty"`
	ExternalID string `json:"externalId,omitempty"`
}

type linkAttestation struct {
	Method Method `json:"method"`
	Issuer string `json:"issuer,omitempty"`
	At     string `json:"at"`
}

// recordOf returns l as a link record. l's principal must be normalized.
func recordOf(l Link) linkRecord {
	rec := linkRecord{
		Type:    habitat_syntax.IdentityLinkCollection.String(),
		Subject: l.Subject.String(),
		Identity: linkIdentity{
			Kind: l.Principal.Kind,
		},
		Attestation: linkAttestation{
			Method: l.Method,
			Issuer: l.Issuer,
			At:     l.At.UTC().Format(syntax.AtprotoDatetimeLayout),
		},
	}
	if l.Principal.Kind == PrincipalAccount {
		rec.Identity.Source = l.Principal.Source
		rec.Identity.ExternalID = l.Principal.Value
	} else {
		rec.Identity.Value = l.Principal.Value
	}
	return rec
}

// parseLinkRecord returns the index row of the link record value, stored at
// rkey in group's identity space, or an error wrapping [ErrInvalidLink] or
// [ErrInvalidPrincipal] for a record the index does not take: one that does
// not decode, has a field its kind needs missing or one it must not have,
// has a method other than the three indexed, or is not at its principal's
// [LinkKey].
func parseLinkRecord(group syntax.DID, rkey syntax.RecordKey, value []byte) (LinkRow, error) {
	var rec linkRecord
	if err := json.Unmarshal(value, &rec); err != nil {
		return LinkRow{}, fmt.Errorf("%w: %w", ErrInvalidLink, err)
	}
	var p Principal
	switch id := rec.Identity; id.Kind {
	case PrincipalEmail:
		if id.Source != "" || id.ExternalID != "" {
			return LinkRow{}, fmt.Errorf("%w: email with an account's fields", ErrInvalidLink)
		}
		p = Principal{Kind: PrincipalEmail, Value: id.Value}
	case PrincipalAccount:
		if id.Value != "" {
			return LinkRow{}, fmt.Errorf("%w: account with a value", ErrInvalidLink)
		}
		p = Principal{Kind: PrincipalAccount, Source: id.Source, Value: id.ExternalID}
	default:
		return LinkRow{}, fmt.Errorf("%w: identity kind %q", ErrInvalidLink, id.Kind)
	}
	p, err := NormalizePrincipal(p)
	if err != nil {
		return LinkRow{}, err
	}
	if rkey != LinkKey(p) {
		return LinkRow{}, fmt.Errorf("%w: key %s is not the key of %s", ErrInvalidLink, rkey, p)
	}
	subject, err := syntax.ParseDID(rec.Subject)
	if err != nil {
		return LinkRow{}, fmt.Errorf("%w: subject: %w", ErrInvalidLink, err)
	}
	a := rec.Attestation
	if !a.Method.indexed() {
		return LinkRow{}, fmt.Errorf("%w: method %q", ErrInvalidLink, a.Method)
	}
	if a.Issuer != "" {
		if _, err := syntax.ParseURI(a.Issuer); err != nil {
			return LinkRow{}, fmt.Errorf("%w: issuer: %w", ErrInvalidLink, err)
		}
	}
	at, err := syntax.ParseDatetime(a.At)
	if err != nil {
		return LinkRow{}, fmt.Errorf("%w: at: %w", ErrInvalidLink, err)
	}
	return LinkRow{
		Group:  group,
		Rkey:   rkey,
		Kind:   p.Kind,
		Source: p.Source,
		Value:  p.Value,
		DID:    subject,
		Method: a.Method,
		Issuer: a.Issuer,
		At:     at.Time().UTC(),
	}, nil
}

// LinkStore writes a group's link records and reads their index. It writes
// through the spaces store the [Observer] is installed on, which keeps the
// index: a store without it writes records the index never sees.
type LinkStore struct {
	db     *gorm.DB
	spaces *spaces.Store
	groups *atgrp.Store
}

// NewLinkStore returns a link store over db, writing records through sp,
// which must be the store pear installs the [Observer] on.
func NewLinkStore(db *gorm.DB, sp *spaces.Store, groups *atgrp.Store) *LinkStore {
	return &LinkStore{db: db, spaces: sp, groups: groups}
}

// Put writes l as the group's link for its principal, creating the group's
// identity space if needed, and replacing any earlier link of the principal,
// subject included. It refuses, writing nothing, a link the index would not
// take ([ErrInvalidPrincipal], [ErrInvalidLink]) and a group that is not one.
func (s *LinkStore) Put(ctx context.Context, l Link) error {
	space, rkey, rec, err := s.prepare(ctx, l)
	if err != nil {
		return err
	}
	_, _, err = s.spaces.PutRecord(ctx, space, l.Group,
		habitat_syntax.IdentityLinkCollection, rkey, rec)
	if err != nil {
		return fmt.Errorf("put link: %w", err)
	}
	return nil
}

// PutGuarded is [LinkStore.Put] with guard run first, in the write's
// transaction, before the identity repo's lock is taken: if guard fails, it
// writes nothing and returns guard's error. A guard that locks a row of the
// bridge (a connection's, FOR SHARE) holds it to the commit, so whatever it
// checked still holds when the link is written; it takes the row before the
// repo lock, in the lock order every bridge path follows.
func (s *LinkStore) PutGuarded(
	ctx context.Context, l Link, guard func(ctx context.Context, tx *gorm.DB) error,
) error {
	space, rkey, rec, err := s.prepare(ctx, l)
	if err != nil {
		return err
	}
	return s.inIdentityRepo(ctx, space, l.Group, guard,
		func(_ *gorm.DB, sp *spaces.Store) error {
			_, _, err := sp.PutRecord(ctx, space, l.Group,
				habitat_syntax.IdentityLinkCollection, rkey, rec)
			if err != nil {
				return fmt.Errorf("put link: %w", err)
			}
			return nil
		})
}

// PutIfAbsent is [LinkStore.Put] for a principal the group has no link for:
// it writes l only if no link of l's principal exists, and reports whether it
// wrote. The check and the write hold the identity repo's lock in one
// transaction, so a link written concurrently is never replaced.
func (s *LinkStore) PutIfAbsent(ctx context.Context, l Link) (bool, error) {
	space, rkey, rec, err := s.prepare(ctx, l)
	if err != nil {
		return false, err
	}
	written := false
	err = s.inIdentityRepo(ctx, space, l.Group, nil, func(_ *gorm.DB, sp *spaces.Store) error {
		_, err := sp.GetRecord(ctx, space, l.Group, habitat_syntax.IdentityLinkCollection, rkey)
		if err == nil {
			return nil
		}
		if !errors.Is(err, spaces.ErrRecordNotFound) {
			return fmt.Errorf("get link: %w", err)
		}
		_, _, err = sp.PutRecord(ctx, space, l.Group,
			habitat_syntax.IdentityLinkCollection, rkey, rec)
		if err != nil {
			return fmt.Errorf("put link: %w", err)
		}
		written = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return written, nil
}

// prepare checks l as [LinkStore.Put] does, ensures the group's identity
// space, and returns it with l's record and its key.
func (s *LinkStore) prepare(
	ctx context.Context, l Link,
) (habitat_syntax.SpaceURI, syntax.RecordKey, spaces.MarshaledRecord, error) {
	var none spaces.MarshaledRecord
	p, err := NormalizePrincipal(l.Principal)
	if err != nil {
		return "", "", none, err
	}
	l.Principal = p
	if l.At.IsZero() {
		return "", "", none, fmt.Errorf("%w: no attestation time", ErrInvalidLink)
	}
	rec := recordOf(l)
	value, err := json.Marshal(rec)
	if err != nil {
		return "", "", none, fmt.Errorf("encode link: %w", err)
	}
	rkey := LinkKey(p)
	if _, err := parseLinkRecord(l.Group, rkey, value); err != nil {
		return "", "", none, err
	}
	if err := s.requireGroup(ctx, l.Group); err != nil {
		return "", "", none, err
	}
	marshaled, err := spaces.MarshalRecord(rec)
	if err != nil {
		return "", "", none, fmt.Errorf("marshal link: %w", err)
	}
	space, err := s.groups.EnsureIdentitySpace(ctx, l.Group)
	if err != nil {
		return "", "", none, err
	}
	return space, rkey, marshaled, nil
}

// AttestOIDC writes the group's [MethodOIDC] link of email to member, who
// just proved the email by signing in through issuer.
func (s *LinkStore) AttestOIDC(
	ctx context.Context, group, member syntax.DID, email emaildomain.Email, issuer string,
) error {
	return s.Put(ctx, Link{
		Group:     group,
		Principal: Principal{Kind: PrincipalEmail, Value: string(email)},
		Subject:   member,
		Method:    MethodOIDC,
		Issuer:    issuer,
		At:        time.Now(),
	})
}

// Delete deletes the group's link for p. Deleting a link that does not
// exist is a no-op.
func (s *LinkStore) Delete(ctx context.Context, group syntax.DID, p Principal) error {
	p, err := NormalizePrincipal(p)
	if err != nil {
		return err
	}
	err = s.spaces.DeleteRecord(ctx, atgrp.IdentitySpace(group), group,
		habitat_syntax.IdentityLinkCollection, LinkKey(p).String())
	if err != nil {
		return fmt.Errorf("delete link: %w", err)
	}
	return nil
}

// DeleteGuarded is [LinkStore.Delete] with guard run first, in the delete's
// transaction, before the identity repo's lock is taken, as
// [LinkStore.PutGuarded] runs it: if guard fails, it deletes nothing and
// returns guard's error.
func (s *LinkStore) DeleteGuarded(
	ctx context.Context,
	group syntax.DID,
	p Principal,
	guard func(ctx context.Context, tx *gorm.DB) error,
) error {
	p, err := NormalizePrincipal(p)
	if err != nil {
		return err
	}
	space := atgrp.IdentitySpace(group)
	return s.inIdentityRepo(ctx, space, group, guard,
		func(_ *gorm.DB, sp *spaces.Store) error {
			err := sp.DeleteRecord(ctx, space, group,
				habitat_syntax.IdentityLinkCollection, LinkKey(p).String())
			if err != nil {
				return fmt.Errorf("delete link: %w", err)
			}
			return nil
		})
}

// DeleteIfSubject deletes the group's link for p only if it links p to
// subject, and reports whether it deleted. The check and the delete hold the
// identity repo's lock in one transaction, so a link another member wrote
// meanwhile is never deleted.
func (s *LinkStore) DeleteIfSubject(
	ctx context.Context, group syntax.DID, p Principal, subject syntax.DID,
) (bool, error) {
	p, err := NormalizePrincipal(p)
	if err != nil {
		return false, err
	}
	space, rkey := atgrp.IdentitySpace(group), LinkKey(p)
	collection := habitat_syntax.IdentityLinkCollection
	deleted := false
	err = s.inIdentityRepo(ctx, space, group, nil, func(_ *gorm.DB, sp *spaces.Store) error {
		rec, err := sp.GetRecord(ctx, space, group, collection, rkey)
		if errors.Is(err, spaces.ErrRecordNotFound) {
			return nil
		} else if err != nil {
			return fmt.Errorf("get link: %w", err)
		}
		value, err := json.Marshal(rec.Value)
		if err != nil {
			return fmt.Errorf("encode link record: %w", err)
		}
		var link linkRecord
		if err := json.Unmarshal(value, &link); err != nil {
			return fmt.Errorf("decode link record: %w", err)
		}
		if link.Subject != subject.String() {
			return nil
		}
		if err := sp.DeleteRecord(ctx, space, group, collection, rkey.String()); err != nil {
			return fmt.Errorf("delete link: %w", err)
		}
		deleted = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// Lookup returns the index row of the group's link for p, if there is one.
func (s *LinkStore) Lookup(
	ctx context.Context, group syntax.DID, p Principal,
) (LinkRow, bool, error) {
	p, err := NormalizePrincipal(p)
	if err != nil {
		return LinkRow{}, false, err
	}
	var rows []LinkRow
	err = s.db.WithContext(ctx).Where(`"group" = ? AND rkey = ?`, group, LinkKey(p)).
		Limit(1).Find(&rows).Error
	if err != nil {
		return LinkRow{}, false, fmt.Errorf("look up link: %w", err)
	}
	if len(rows) == 0 {
		return LinkRow{}, false, nil
	}
	return rows[0], true, nil
}

// ForSubject returns the index rows of the group's links to did, by key.
func (s *LinkStore) ForSubject(ctx context.Context, group, did syntax.DID) ([]LinkRow, error) {
	var rows []LinkRow
	err := s.db.WithContext(ctx).Where(`"group" = ? AND did = ?`, group, did).
		Order("rkey").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list links of %s: %w", did, err)
	}
	return rows, nil
}

// Rebuild replaces the group's index rows with those of its link records,
// taking and skipping records as the [Observer] does, in one transaction. It
// inserts no job. The records are listed in that transaction, under the lock
// every write to the group's identity repo holds, so a link written
// concurrently either commits before the listing, and is in it, or after
// the rebuild, and the [Observer] indexes it then: it is never listed out
// and its row deleted. Whether the lock is held cannot be shown by a test
// without a hook between the listing and the commit, which the store does
// not have; on SQLite writers are serialized whatever the lock.
//
// Nothing in pear calls it yet: it is an operator and test tool, for an
// index that has drifted from the records, not wired to any job or command.
func (s *LinkStore) Rebuild(ctx context.Context, group syntax.DID) error {
	if err := s.requireGroup(ctx, group); err != nil {
		return err
	}
	space := atgrp.IdentitySpace(group)
	collection := habitat_syntax.IdentityLinkCollection
	return s.inIdentityRepo(ctx, space, group, nil, func(tx *gorm.DB, sp *spaces.Store) error {
		records, err := sp.ListRecords(ctx, space, group, &collection)
		if err != nil {
			return fmt.Errorf("list link records: %w", err)
		}
		rows := make([]LinkRow, 0, len(records))
		for _, rec := range records {
			value, err := json.Marshal(rec.Value)
			if err != nil {
				return fmt.Errorf("encode link record %s: %w", rec.Rkey, err)
			}
			row, err := parseLinkRecord(group, rec.Rkey, value)
			if err != nil {
				logSkippedLink(ctx, space, rec.Rkey, err)
				continue
			}
			rows = append(rows, row)
		}
		if err := tx.Where(`"group" = ?`, group).Delete(&LinkRow{}).Error; err != nil {
			return fmt.Errorf("clear links: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		if err := tx.CreateInBatches(rows, 500).Error; err != nil {
			return fmt.Errorf("insert links: %w", err)
		}
		return nil
	})
}

// inIdentityRepo runs fn in one transaction holding the lock on group's repo
// of its identity space, with a spaces store on that transaction whose
// notifications are held back until it commits and dropped if it does not.
// Every link write that reads before it writes goes through it, so all take
// the lock the same way. guard, if not nil, runs first in the transaction,
// before the repo lock.
func (s *LinkStore) inIdentityRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	group syntax.DID,
	guard func(ctx context.Context, tx *gorm.DB) error,
	fn func(tx *gorm.DB, sp *spaces.Store) error,
) error {
	var end func(context.Context, bool)
	committed := false
	defer func() {
		if end != nil {
			end(ctx, committed)
		}
	}()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		end = s.spaces.DeferNotifications(tx)
		if guard != nil {
			if err := guard(ctx, tx); err != nil {
				return err
			}
		}
		sp := s.spaces.WithTx(tx)
		if err := sp.LockRepo(ctx, space, group); err != nil {
			return err
		}
		return fn(tx, sp)
	})
	committed = err == nil
	return err
}

func (s *LinkStore) requireGroup(ctx context.Context, did syntax.DID) error {
	ok, err := s.groups.IsGroup(ctx, did)
	if err != nil {
		return fmt.Errorf("check group: %w", err)
	}
	if !ok {
		return fmt.Errorf("%w: %s is not a group", ErrInvalidLink, did)
	}
	return nil
}
