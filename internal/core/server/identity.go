// Package server wires an HTTPS deployment to Taskline's existing local core.
package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/remote"
)

const identityFile = "access.json"

// Directory is the private state of one server installation.
type Directory string

func (d Directory) path(name string) string { return filepath.Join(string(d), name) }

func (d Directory) check() error {
	info, err := os.Lstat(string(d))
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("server directory must be private and owned by this user")
	}
	return nil
}

// Access loads the live credentials. Invalid state never bootstraps a new owner.
func (d Directory) Access() (remote.Access, error) {
	if err := d.check(); err != nil {
		return remote.Access{}, err
	}
	b, err := privfile.Read(d.path(identityFile), 4096)
	if err != nil {
		return remote.Access{}, err
	}
	var a remote.Access
	if err = json.Unmarshal(b, &a, json.RejectUnknownMembers(true)); err != nil ||
		a.ServerID == "" || a.Owner == [32]byte{} || a.Reader == a.Owner {
		return remote.Access{}, errors.New("invalid server identity")
	}
	return a, nil
}

// Issue atomically initializes or rotates a credential under a process lock.
// Only the returned string contains the bearer. This file is separate from task backups.
func (d Directory) Issue(action string) (token string, err error) {
	if !filepath.IsAbs(string(d)) {
		return "", errors.New("an absolute data directory is required")
	}
	if mkdirErr := os.MkdirAll(string(d), privfile.DirMode); mkdirErr != nil {
		return "", mkdirErr
	}
	if checkErr := d.check(); checkErr != nil {
		return "", checkErr
	}
	lock, err := runtime.TryLock(d.path(".access.lock"))
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	return d.issueLocked(action)
}

func (d Directory) issueLocked(action string) (string, error) {
	a, err := d.Access()
	if action == "init" {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", errors.New("refusing to replace an existing identity")
		}
		id, idErr := ids.Random().NewUUID()
		if idErr != nil {
			return "", idErr
		}
		a.ServerID = id.String()
	} else if err != nil {
		return "", err
	}
	var secret [32]byte
	rand.Read(secret[:])
	token := "tlsrv_" + base64.RawURLEncoding.EncodeToString(secret[:])
	hash := sha256.Sum256([]byte(token))
	switch action {
	case "init", "rotate":
		a.Owner = hash
	case "reader":
		a.Reader = hash
	default:
		return "", fmt.Errorf("unknown credential operation %q", action)
	}
	encoded, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	stage, err := privfile.Stage(string(d), identityFile, encoded)
	if err != nil {
		return "", err
	}
	if err := stage.Publish(); err != nil {
		return "", err
	}
	return token, nil
}
