package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

var errArchivedSession = errors.New("the archived session is read-only")

// Every mutation resolves the authoritative live state first. A catalog is
// consulted only to explain why an explicitly selected archive is read-only.
func resolveWritableSession(id, ref string) (sessionRef, error) {
	session, err := resolveSessionSelector(id, ref, nil)
	if (err == nil && ref != "") || (id == "" && ref == "") || (id != "" && ref != "") {
		return session, err
	}
	home, homeErr := devconfig.Home()
	if homeErr != nil {
		return session, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	db, openErr := readindex.OpenArchiveCatalog(ctx, home)
	if openErr != nil {
		return session, err
	}
	defer db.Close()
	if ref != "" {
		if backupID, _ := archivedSessionProvenance(ctx, db, ref); backupID != "" {
			return sessionRef{}, errArchivedSession
		}
	} else {
		for _, candidate := range listBrowseSessions(db) {
			if candidate.backupID == "" || candidate.state.SessionID != id {
				continue
			}
			if err == nil {
				return sessionRef{}, errors.New("the session ID also names archived history and is ambiguous")
			}
			return sessionRef{}, errArchivedSession
		}
	}
	return session, err
}

// A provenance claim applies unless an independent, valid destination file
// establishes the identical tool, agent, checkout and session identity.
func archivedSessionProvenance(ctx context.Context, db *readindex.DB, ref string) (string, error) {
	tool, backupID, err := db.SessionArchive(ctx, ref)
	if err != nil || backupID == "" {
		return "", err
	}
	dir, err := constraints.SessionsDir(tool)
	if err != nil {
		return backupID, nil
	}
	file := strings.TrimPrefix(ref, sessionRefPrefix) + ".json"
	raw, err := devconfig.ReadRegularNoFollow(filepath.Join(dir, file), sessionstate.MaxFileBytes)
	if err != nil {
		return backupID, nil
	}
	if e, ok := sessionstate.DecodeEntry(file, raw); ok && e.Scope.Provider == tool {
		if _, valid := constraints.StateFromEntry(e); valid {
			return "", nil
		}
	}
	return backupID, nil
}

// Keep the live diagnostic's file-only behavior. Archived scopes use the
// retained store because there is no authoritative destination journal.
func readRawSessionTimeline(ctx context.Context, dir, ref string, page int) (readindex.FreshTimeline, string, error) {
	if home, err := devconfig.Home(); err == nil {
		db, err := readindex.OpenArchiveCatalog(ctx, home)
		if err == nil {
			defer db.Close()
			id, err := archivedSessionProvenance(ctx, db, ref)
			if err != nil {
				return readindex.FreshTimeline{}, "", err
			}
			if id != "" {
				raw, err := db.ReadArchivedRaw(ctx, ref, page)
				return raw, id, err
			}
		}
	}
	raw, err := readindex.ReadFreshTimeline(ctx, dir, ref, page)
	return raw, "", err
}
