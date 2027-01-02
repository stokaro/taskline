package agents

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
)

const hostFile = "enrollment.json"

// Host is the worker's private enrollment, never an argument or a log field.
// Address is the independently configured TLS endpoint, not supplied by
// the enrollment receipt.
type Host struct {
	Address string `json:"address"`
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Token   Token  `json:"token"`
}

func (h Host) valid() bool {
	name, port, err := net.SplitHostPort(h.Address)
	if err != nil || name == "" || strings.ContainsAny(name, " /\\@%#?\r\n\t") {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || !validID(h.ID) || h.Version < 1 || len(h.Token) != 47 || !strings.HasPrefix(string(h.Token), "tla_") {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(string(h.Token[4:]))
	return err == nil && len(raw) == 32
}

// LoadHost reads a service-user-only configuration on the agent machine.
func LoadHost(dir string) (Host, error) {
	if !filepath.IsAbs(dir) || privfile.PrepareDirectory(dir) != nil {
		return Host{}, ErrDenied
	}
	raw, err := privfile.Read(filepath.Join(dir, hostFile), 4096)
	if err != nil {
		return Host{}, err
	}
	var h Host
	if json.Unmarshal(raw, &h, json.RejectUnknownMembers(true)) != nil || !h.valid() {
		return Host{}, ErrDenied
	}
	return h, nil
}

// Enrollment selects first provisioning or a token rotation.
type Enrollment int

const (
	// First refuses to replace an enrollment.
	First Enrollment = iota
	// Replacement requires a newer generation for the same host.
	Replacement
)

// Enroll installs an issuance response on the worker. A replacement must
// be an explicit, newer token for the same host and server address.
func Enroll(dir, address string, input io.Reader, mode Enrollment) (err error) {
	if !filepath.IsAbs(dir) || privfile.PrepareDirectory(dir) != nil {
		return ErrDenied
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxFile+1))
	var receipt Result
	if err != nil || len(raw) > maxFile || json.Unmarshal(raw, &receipt, json.RejectUnknownMembers(true)) != nil || len(receipt.Agents) != 1 {
		return ErrDenied
	}
	a := receipt.Agents[0]
	h := Host{Address: address, ID: a.ID, Version: a.Generation, Token: receipt.Issued}
	if !h.valid() || a.Deleted {
		return ErrDenied
	}
	data, err := json.Marshal(h)
	if err != nil {
		return ErrDenied
	}
	stage, err := privfile.Stage(dir, hostFile, data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stage.Discard()) }()
	lock, err := runtime.TryLock(filepath.Join(dir, runtime.LockName))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	if !h.canInstall(dir, mode) {
		return ErrDenied
	}
	return stage.Publish()
}

func (h Host) canInstall(dir string, mode Enrollment) bool {
	switch mode {
	case Replacement:
		old, err := LoadHost(dir)
		return err == nil && old.Address == h.Address && old.ID == h.ID && old.Version < h.Version
	case First:
		_, err := os.Lstat(filepath.Join(dir, hostFile))
		return errors.Is(err, fs.ErrNotExist)
	default:
		return false
	}
}
