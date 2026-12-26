package storage

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestStorageWindowsIdentityAndMove(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "trash")
	if err := os.Mkdir(dst, 0700); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"file", "dir"} {
		t.Run(kind, func(t *testing.T) {
			source := filepath.Join(base, kind)
			target := filepath.Join(dst, kind)
			if kind == "file" {
				if err := os.WriteFile(source, []byte("saved"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(source, 0700); err != nil {
				t.Fatal(err)
			}
			id, err := lstatIdent(source)
			if err != nil {
				t.Fatal(err)
			}
			user, err := windows.GetCurrentProcessToken().GetTokenUser()
			if err != nil {
				t.Fatal(err)
			}
			if id.Uid != user.User.Sid.String() || id.Kind != kind || id.Generation == "" || id.Dev == 0 {
				t.Fatalf("invalid %s identity", kind)
			}
			wrong := id
			wrong.Uid += "-1"
			if err := moveExact(source, &wrong, dst, kind); !errors.Is(err, errChanged) {
				t.Fatalf("foreign owner: %v", err)
			}
			if err := moveExact(source, &id, dst, "..\\outside"); !errors.Is(err, errChanged) {
				t.Fatalf("traversal: %v", err)
			}
			if err := os.WriteFile(target, []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := moveExact(source, &id, dst, kind); err == nil {
				t.Fatal("overwrote destination")
			}
			if b, err := os.ReadFile(target); err != nil || string(b) != "existing" {
				t.Fatalf("destination changed: %v", err)
			}
			if kind == "file" {
				// Make tunneling observable even when both files were created
				// within the same Windows clock tick.
				h, err := openDiskObject(target, windows.FILE_WRITE_ATTRIBUTES, 0)
				if err != nil {
					t.Fatal(err)
				}
				older := windows.NsecToFiletime(id.Birth.Add(-time.Hour).UnixNano())
				err = windows.SetFileTime(h, &older, nil, nil)
				windows.CloseHandle(h)
				if err != nil {
					t.Fatal(err)
				}
				conflict, err := lstatIdent(target)
				if err != nil || conflict.Birth.Equal(id.Birth) {
					t.Fatalf("expected distinct creation times: %v", err)
				}
			}
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			held, err := openDiskObject(source, windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
			if err != nil {
				t.Fatal(err)
			}
			err = moveExact(source, &id, dst, kind)
			windows.CloseHandle(held)
			if !errors.Is(err, syscall.EBUSY) {
				t.Fatalf("sharing violation: %v", err)
			}
			if err := moveExact(source, &id, dst, kind); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("source remains: %v", err)
			}
			got, err := lstatIdent(target)
			if err != nil || !sameObject(got, id) {
				t.Fatalf("lost identity: %v", err)
			}
		})
	}
}

func TestStorageWindowsRejectReparse(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "real")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(dir, link); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("symlink creation requires Developer Mode or privilege")
		}
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(link, "file")} {
		if _, err := lstatIdent(path); err == nil {
			t.Fatal("accepted reparse point")
		}
	}
}

func TestStorageWindowsPrivateDirectory(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "scratch")
	if err := privateDir(path); err != nil {
		t.Fatal(err)
	}
	if err := privateDir(path); err != nil {
		t.Fatal(err)
	}
	if err := privateDir(filepath.Join(path, "child")); err != nil {
		t.Fatal(err)
	}
	if err := privateDir(base); err == nil {
		t.Fatal("accepted inherited ACL")
	}
}
