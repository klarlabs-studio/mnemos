package config

import (
	"os"
	"slices"
	"strings"
)

// Every secret is sent to some address. Who each belongs to, and which address
// the secret was written beside, decides whether it goes there. This file is the
// only place that decides it; every command and client asks it.

// Owner is who named a value.
type Owner int

const (
	// Typed was given with the command being run.
	Typed Owner = iota + 1
	// Person is the person's variable, their own file or a file they named.
	Person
	// Project came with the folder: its mnemos.yaml or its connection file.
	Project
	// Both is an address only: a provider's own, which the person and the
	// project each name.
	Both
)

// Secret is a token or key, whose it is, and the address written in the same
// place, empty where there is none.
type Secret struct {
	Value  string
	Owner  Owner
	Beside string
}

// MaySend is the table. A secret typed with the command goes where the command
// goes. Any other goes only to an address of the same owner, or of both, and
// one written beside an address only to that one.
//
// With no address beside it the two owners differ. A project's secret goes
// nowhere: anything can have put it into a file of the folder, and nothing says
// what it is for. The person's goes to any of their own addresses: a variable
// or a file holding only a token is how one is set.
func MaySend(address string, owner Owner, s Secret) bool {
	trim := func(a string) string { return strings.TrimRight(strings.TrimSpace(a), "/") }
	switch {
	case s.Value == "":
		return false
	case s.Owner == Typed:
		return true
	case owner != Both && (s.Owner == Project) != (owner == Project):
		return false
	case s.Owner == Project && s.Beside == "":
		return false
	default:
		return s.Beside == "" || trim(s.Beside) == trim(address)
	}
}

// Choose returns the first of secrets that may go to address, and those before
// it that may not.
func Choose(address string, owner Owner, secrets ...Secret) (chosen Secret, withheld []Secret) {
	for _, s := range secrets {
		if s.Value == "" {
			continue
		}
		if MaySend(address, owner, s) {
			return s, withheld
		}
		withheld = append(withheld, s)
	}
	return Secret{}, withheld
}

// Secrets are the places this run holds the secret env in, the variable first,
// then the person's own file, then a confirmed project file. addressEnv names
// the address the files write it beside.
func Secrets(env, addressEnv string) []Secret {
	return loaded.secrets(env, addressEnv, loaded.ownFile())
}

func (r *Report) secrets(env, addressEnv string, own map[string]string) []Secret {
	var out []Secret
	// A variable is what this process was given: nothing a file set.
	if v := os.Getenv(env); !slices.Contains(r.Applied, env) && !slices.Contains(r.Own, env) && v != "" {
		out = append(out, Secret{Value: v, Owner: Person})
	}
	if v := own[env]; v != "" {
		out = append(out, Secret{Value: v, Owner: Person, Beside: own[addressEnv]})
	}
	if v := r.confirmed[env]; r.Project && v != "" {
		out = append(out, Secret{Value: v, Owner: Project, Beside: r.confirmed[addressEnv]})
	}
	return out
}

// ownFile is what the person's own file says, or the file they named.
func (r *Report) ownFile() map[string]string {
	if r.named != nil {
		return r.named
	}
	return r.ownValues()
}
