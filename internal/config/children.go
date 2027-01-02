package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
)

// startEnv is the environment as this process was given it.
var startEnv []string

// StartEnviron is the environment from before the config file was applied. A
// process started with it reads the files itself and decides for itself, so it
// cannot take a project's value for the person's own variable.
func StartEnviron() []string {
	if startEnv == nil {
		return os.Environ()
	}
	return slices.Clone(startEnv)
}

// FromProject reports whether env still holds what a project's file gave it in
// this run. A child reads that from the file itself.
func FromProject(env string) bool {
	value, ok := loaded.values[env]
	return ok && loaded.Project && slices.Contains(loaded.Applied, env) && os.Getenv(env) == value
}

// ConfirmWritten confirms the project file at path when every value in it that
// waits is one of written, by its name in the file: what the person asked for in
// this run. needed says whether anything waits at all.
func ConfirmWritten(path string, written map[string]string, person bool) (confirmed, needed bool, err error) {
	if !IsProjectFile("", path) {
		return false, false, nil
	}
	cfg, err := Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	folder := projectFolder(path)
	gated := map[string]string{}
	asked := true
	values := cfg.EnvOverrides()
	typed := maps.Clone(values)
	fromFolder(values, folder)
	for env, value := range values {
		if !waits(env, value, folder) {
			continue
		}
		gated[env] = value
		for _, g := range gates {
			if g.env != env {
				continue
			}
			if written[g.yaml] != typed[env] {
				asked = false
			}
			// An address that is never used is not called confirmed.
			if g.address {
				if _, err := ReadAddress(value); err != nil {
					person = false
				}
			}
		}
	}
	if len(gated) == 0 {
		return false, false, nil
	}
	if !person || !asked {
		return false, true, nil
	}
	return true, true, ConfirmSettings(folder, Digest(folder, gated))
}

// Refused reports the address in values that would be written into the project's
// file at path and never used from there. The error never repeats the address.
func Refused(path string, values map[string]string) error {
	if !IsProjectFile("", path) {
		return nil
	}
	for _, g := range gates {
		if value := values[g.yaml]; g.address && value != "" {
			if _, err := ReadAddress(value); err != nil {
				return fmt.Errorf("%s would not be used from a project's file: %w; set %s yourself, or write it in your own config", g.yaml, err, g.env)
			}
		}
	}
	return nil
}
