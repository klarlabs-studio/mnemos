package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/filelock"
)

// TrustList is what the person has confirmed. It lives in their config folder,
// never in a project.
type TrustList struct {
	// Settings maps a project folder to the digest of the values confirmed for
	// its mnemos.yaml.
	Settings map[string]string `json:"settings,omitempty"`
	// Addresses are registry addresses confirmed by `registry connect`.
	Addresses []TrustedAddress `json:"registries,omitempty"`
	// Files are, per project folder, its files the person allowed to lead out of
	// it, and where to.
	Files map[string]map[string]string `json:"files,omitempty"`
	// Made are files mnemos made on this machine, or the person confirmed: the
	// path, and the hash of the content where that counts.
	Made map[string]string `json:"made,omitempty"`
}

// TrustedAddress is one registry address for one project.
type TrustedAddress struct {
	Project string `json:"project"`
	URL     string `json:"url"`
	// Token is the hash of the token the person gave that connect, so that
	// another one put into the project's file later is not taken for it.
	Token string `json:"token,omitempty"`
}

// TrustPath is the file of the list, empty where the person has no folder.
func TrustPath() string {
	dir := UserDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "trusted-projects.json")
}

// ReadTrust returns the list, empty when there is none.
func ReadTrust() (TrustList, error) {
	var out TrustList
	if TrustPath() == "" {
		return out, nil
	}
	raw, err := os.ReadFile(TrustPath()) //nolint:gosec // G304: a file mnemos writes in the user's config folder
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return TrustList{}, fmt.Errorf("read %s: %w", TrustPath(), err)
	}
	return out, nil
}

// HasAddress reports whether url was confirmed for project.
func (l TrustList) HasAddress(project, url string) bool {
	return slices.ContainsFunc(l.Addresses, at(project, url))
}

// HasToken reports whether token is the one the confirmed connect of url in
// project was given.
func (l TrustList) HasToken(project, url, token string) bool {
	i := slices.IndexFunc(l.Addresses, at(project, url))
	return i >= 0 && token != "" && l.Addresses[i].Token == hashed(token)
}

func at(project, url string) func(TrustedAddress) bool {
	p := RealPath(project)
	return func(a TrustedAddress) bool { return a.Project == p && a.URL == url }
}

func hashed(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// HasSettings reports whether the values with this digest were confirmed for
// project.
func (l TrustList) HasSettings(project, digest string) bool {
	return l.Settings[RealPath(project)] == digest
}

// ConfirmSettings notes the values the person confirmed for project.
func ConfirmSettings(project, digest string) error {
	return changeTrust(func(l *TrustList) {
		if l.Settings == nil {
			l.Settings = map[string]string{}
		}
		l.Settings[RealPath(project)] = digest
	})
}

// ConfirmAddress notes a registry address the person connected project to, and
// the token that connect saved.
func ConfirmAddress(project, url, token string) error {
	return changeTrust(func(l *TrustList) {
		l.Addresses = append(slices.DeleteFunc(l.Addresses, at(project, url)),
			TrustedAddress{Project: RealPath(project), URL: url, Token: hashed(token)})
	})
}

// Revoke takes back everything confirmed for the folder project and what lies
// in it. Nothing of the project is opened for that.
func Revoke(project string) error {
	return changeTrust(func(l *TrustList) {
		p := RealPath(project)
		under := func(path string) bool { return path == p || strings.HasPrefix(path, p+string(filepath.Separator)) }
		maps.DeleteFunc(l.Settings, func(folder, _ string) bool { return under(folder) })
		maps.DeleteFunc(l.Files, func(folder string, _ map[string]string) bool { return under(folder) })
		maps.DeleteFunc(l.Made, func(path, _ string) bool { return under(path) })
		l.Addresses = slices.DeleteFunc(l.Addresses, func(a TrustedAddress) bool { return under(a.Project) })
	})
}

const lockWait = 10 * time.Second

// changeTrust reads, changes and replaces the list while holding a lock file, so
// that two sessions cannot lose each other's entry. The new list is written
// beside it and renamed over it, so a reader never sees half of one.
func changeTrust(change func(*TrustList)) error {
	path := TrustPath()
	if path == "" {
		return errors.New("there is no place to keep what you confirm: set HOME, or XDG_CONFIG_HOME to an absolute folder")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// The system's lock is dropped however its holder ends, so the file is
	// never removed and none is ever old.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: beside the list
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	for deadline := time.Now().Add(lockWait); ; time.Sleep(10 * time.Millisecond) {
		err := filelock.TryLock(lock)
		if err == nil {
			break
		}
		if !errors.Is(err, filelock.ErrHeld) || time.Now().After(deadline) {
			return fmt.Errorf("lock %s: %w", lock.Name(), err)
		}
	}

	list, err := ReadTrust()
	if err != nil {
		return err
	}
	change(&list)
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(raw)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
