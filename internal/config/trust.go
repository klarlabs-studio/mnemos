package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// TrustList is what the person has confirmed. It lives in their config folder,
// never in a project.
type TrustList struct {
	// Settings maps a project folder to the digest of the values confirmed for
	// its mnemos.yaml.
	Settings map[string]string `json:"settings,omitempty"`
	// Addresses are registry addresses confirmed by `registry connect`.
	Addresses []TrustedAddress `json:"registries,omitempty"`
}

// TrustedAddress is one registry address for one project.
type TrustedAddress struct {
	Project string `json:"project"`
	URL     string `json:"url"`
}

// TrustPath is the file of the list.
func TrustPath() string { return filepath.Join(filepath.Dir(UserFile()), "trusted-projects.json") }

// ReadTrust returns the list, empty when there is none.
func ReadTrust() (TrustList, error) {
	var out TrustList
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
	return slices.Contains(l.Addresses, TrustedAddress{Project: RealPath(project), URL: url})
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

// ConfirmAddress notes a registry address the person connected project to.
func ConfirmAddress(project, url string) error {
	return changeTrust(func(l *TrustList) {
		if !l.HasAddress(project, url) {
			l.Addresses = append(l.Addresses, TrustedAddress{Project: RealPath(project), URL: url})
		}
	})
}

// Revoke takes back everything confirmed for project.
func Revoke(project string) error {
	return changeTrust(func(l *TrustList) {
		p := RealPath(project)
		delete(l.Settings, p)
		l.Addresses = slices.DeleteFunc(l.Addresses, func(a TrustedAddress) bool { return a.Project == p })
	})
}

const (
	lockWait  = 10 * time.Second
	lockStale = 30 * time.Second
)

// changeTrust reads, changes and replaces the list while holding a lock file, so
// that two sessions cannot lose each other's entry. The new list is written
// beside it and renamed over it, so a reader never sees half of one.
func changeTrust(change func(*TrustList)) error {
	path := TrustPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock := path + ".lock"
	for deadline := time.Now().Add(lockWait); ; {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: beside the list
		if err == nil {
			_ = f.Close()
			break
		}
		if info, statErr := os.Stat(lock); statErr == nil && time.Since(info.ModTime()) > lockStale {
			_ = os.Remove(lock) // left by a run that did not finish
			continue
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("another run holds %s: %w", lock, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer func() { _ = os.Remove(lock) }()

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
