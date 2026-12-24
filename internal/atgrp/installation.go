package atgrp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// installMethod is the method whose rpc: permission lets a member install
// apps on a group.
const installMethod syntax.NSID = "network.habitat.app.install"

var (
	// ErrNotInstalled is returned for an app that is not installed on a
	// group. Changing a removed installation returns it too.
	ErrNotInstalled = errors.New("app is not installed")
	// ErrMayNotInstall is returned for an approver whose current roles don't
	// let them install apps.
	ErrMayNotInstall = errors.New("not allowed to install apps")
	// ErrRemovedSinceApproval is returned for an approval given before the
	// app was removed.
	ErrRemovedSinceApproval = errors.New("app was removed after it was approved")
	// ErrApprovalSuperseded is returned for an approval older than the one an
	// installed app has.
	ErrApprovalSuperseded = errors.New("a newer approval has replaced this one")
)

// InstallationStatus is whether an installation gives its app access: only an
// active one does.
type InstallationStatus string

const (
	InstallationActive  InstallationStatus = "active"
	InstallationPaused  InstallationStatus = "paused"
	InstallationRemoved InstallationStatus = "removed"
)

// InstalledApp is an app a group's admin approved to act on its own, as the
// group's members space records it.
type InstalledApp struct {
	ID         groupactor.InstallationID
	ClientID   groupactor.ClientID
	Scopes     []string
	Status     InstallationStatus
	ApprovedBy syntax.DID
	ApprovedAt time.Time
	RemovedAt  time.Time // zero unless removed
}

// InstallInput is ApprovedBy's approval of an app on Group, for Scopes.
type InstallInput struct {
	Group      syntax.DID
	ClientID   groupactor.ClientID
	Scopes     []string
	ApprovedBy syntax.DID
	ApprovedAt time.Time
}

// Install records an approval. For an app already installed it replaces the
// scopes and approver and keeps the rest, so a paused app stays paused. After
// a removal it makes a new installation. An approval older than the removal or
// than the app's current approval is refused.
func (s *Store) Install(ctx context.Context, in InstallInput) (InstalledApp, error) {
	if err := CheckInstallationScopes(in.Group, in.Scopes); err != nil {
		return InstalledApp{}, err
	}
	var app InstalledApp
	err := s.WithGroupTx(ctx, in.Group, func(tx *gorm.DB) error {
		store := s.WithTx(tx)
		// AllowsMethod gives the group account everything, but an approver is
		// a person.
		if in.ApprovedBy == in.Group {
			return ErrMayNotInstall
		}
		allowed, err := store.AllowsMethod(ctx, in.Group, in.ApprovedBy, installMethod)
		if err != nil {
			return fmt.Errorf("check approver: %w", err)
		}
		if !allowed {
			return ErrMayNotInstall
		}

		app, err = store.InstalledApp(ctx, in.Group, in.ClientID)
		switch {
		case errors.Is(err, ErrNotInstalled):
			app = newInstallation(in.ClientID)
		case err != nil:
			return err
		case app.Status == InstallationRemoved:
			if !in.ApprovedAt.After(app.RemovedAt) {
				return ErrRemovedSinceApproval
			}
			app = newInstallation(in.ClientID)
		case in.ApprovedAt.Before(app.ApprovedAt):
			return ErrApprovalSuperseded
		}
		app.Scopes = append([]string{}, in.Scopes...)
		app.ApprovedBy = in.ApprovedBy
		app.ApprovedAt = in.ApprovedAt.UTC()
		return store.putInstalledApp(ctx, in.Group, app)
	})
	if err != nil {
		return InstalledApp{}, fmt.Errorf("install app: %w", err)
	}
	return app, nil
}

// newInstallation is an active installation of client under a new ID.
func newInstallation(client groupactor.ClientID) InstalledApp {
	return InstalledApp{
		ID:       groupactor.InstallationID(rand.Text()), // at least 128 random bits
		ClientID: client,
		Status:   InstallationActive,
	}
}

// InstalledApp returns client's installation on group in any status, or
// ErrNotInstalled.
func (s *Store) InstalledApp(
	ctx context.Context, group syntax.DID, client groupactor.ClientID,
) (InstalledApp, error) {
	rkey, err := habitat_syntax.AppAccessRkey(string(client))
	if err != nil {
		// No record can have this key.
		return InstalledApp{}, ErrNotInstalled
	}
	record, err := s.spaces.GetRecord(
		ctx, MembersSpace(group), group, habitat_syntax.InstallationCollection, rkey,
	)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return InstalledApp{}, ErrNotInstalled
	}
	if err != nil {
		return InstalledApp{}, fmt.Errorf("get installation record: %w", err)
	}
	return readInstalledApp(record)
}

// ListInstalledApps returns every app installed on group, removed ones
// included, in no particular order.
func (s *Store) ListInstalledApps(ctx context.Context, group syntax.DID) ([]InstalledApp, error) {
	collection := habitat_syntax.InstallationCollection
	records, err := s.spaces.ListRecords(ctx, MembersSpace(group), group, &collection)
	if err != nil {
		return nil, fmt.Errorf("list installation records: %w", err)
	}
	apps := make([]InstalledApp, len(records))
	for i, record := range records {
		if apps[i], err = readInstalledApp(&record); err != nil {
			return nil, err
		}
	}
	return apps, nil
}

// SetInstallationPaused pauses or resumes client's installation on group.
func (s *Store) SetInstallationPaused(
	ctx context.Context, group syntax.DID, client groupactor.ClientID, paused bool,
) error {
	return s.changeInstallation(ctx, group, client, func(app *InstalledApp) {
		app.Status = InstallationActive
		if paused {
			app.Status = InstallationPaused
		}
	})
}

// RemoveInstallation ends client's installation on group for good. The record
// stays, marked removed.
func (s *Store) RemoveInstallation(
	ctx context.Context, group syntax.DID, client groupactor.ClientID,
) error {
	return s.changeInstallation(ctx, group, client, func(app *InstalledApp) {
		app.Status = InstallationRemoved
		app.RemovedAt = time.Now().UTC()
	})
}

// changeInstallation applies change to client's installation on group, which
// must not be removed.
func (s *Store) changeInstallation(
	ctx context.Context,
	group syntax.DID,
	client groupactor.ClientID,
	change func(*InstalledApp),
) error {
	err := s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		store := s.WithTx(tx)
		app, err := store.InstalledApp(ctx, group, client)
		if err != nil {
			return err
		}
		if app.Status == InstallationRemoved {
			return ErrNotInstalled
		}
		change(&app)
		return store.putInstalledApp(ctx, group, app)
	})
	if err != nil {
		return fmt.Errorf("change installation: %w", err)
	}
	return nil
}

// putInstalledApp stores app. Run it inside WithGroupTx.
func (s *Store) putInstalledApp(ctx context.Context, group syntax.DID, app InstalledApp) error {
	rkey, err := habitat_syntax.AppAccessRkey(string(app.ClientID))
	if err != nil {
		return fmt.Errorf("construct installation rkey: %w", err)
	}
	// Times keep their fractions: an approval and a removal within a second
	// of each other are still in order.
	record := habitat_api.NetworkHabitatAppInstallation{
		Id:         string(app.ID),
		ClientId:   string(app.ClientID),
		Scopes:     app.Scopes,
		Status:     string(app.Status),
		ApprovedBy: app.ApprovedBy.String(),
		ApprovedAt: app.ApprovedAt.Format(time.RFC3339Nano),
	}
	if !app.RemovedAt.IsZero() {
		record.RemovedAt = app.RemovedAt.Format(time.RFC3339Nano)
	}
	value, err := spaces.MarshalRecord(record)
	if err != nil {
		return fmt.Errorf("marshal installation record: %w", err)
	}
	if _, _, err := s.spaces.PutRecord(
		ctx, MembersSpace(group), group, habitat_syntax.InstallationCollection, rkey, value,
	); err != nil {
		return fmt.Errorf("put installation record: %w", err)
	}
	return nil
}

func readInstalledApp(record *spaces.Record) (InstalledApp, error) {
	var stored habitat_api.NetworkHabitatAppInstallation
	if err := decodeRecord(
		record.Value, habitat_syntax.InstallationCollection.String(), &stored,
	); err != nil {
		return InstalledApp{}, err
	}
	app := InstalledApp{
		ID:         groupactor.InstallationID(stored.Id),
		ClientID:   groupactor.ClientID(stored.ClientId),
		Scopes:     stored.Scopes,
		Status:     InstallationStatus(stored.Status),
		ApprovedBy: syntax.DID(stored.ApprovedBy),
	}
	switch app.Status {
	case InstallationActive, InstallationPaused, InstallationRemoved:
	default:
		return InstalledApp{}, fmt.Errorf(
			"%w: installation status %q", ErrInvalidRecord, stored.Status)
	}
	var err error
	if app.ApprovedAt, err = time.Parse(time.RFC3339, stored.ApprovedAt); err != nil {
		return InstalledApp{}, fmt.Errorf("%w: installation approvedAt: %w", ErrInvalidRecord, err)
	}
	if app.Status == InstallationRemoved {
		if app.RemovedAt, err = time.Parse(time.RFC3339, stored.RemovedAt); err != nil {
			return InstalledApp{}, fmt.Errorf(
				"%w: installation removedAt: %w", ErrInvalidRecord, err)
		}
	}
	return app, nil
}
