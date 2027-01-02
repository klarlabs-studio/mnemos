package config

import "testing"

// The whole table: whose the address is, whose the secret is, and what it was
// written beside.
func TestMaySend(t *testing.T) {
	const a, b = "https://a.invalid", "https://b.invalid"
	beside := map[string]string{"nothing": "", "this address": a + "/", "another": b}
	for _, tc := range []struct {
		address, secret Owner
		// sent for each of beside.
		nothing, this, another bool
	}{
		{Person, Typed, true, true, true},
		{Person, Person, true, true, false},
		{Person, Project, false, false, false},
		{Project, Typed, true, true, true},
		{Project, Person, false, false, false},
		{Project, Project, false, true, false},
		{Typed, Typed, true, true, true},
		{Typed, Person, true, true, false},
		{Typed, Project, false, false, false},
		// Both name the provider whose own address it is.
		{Both, Typed, true, true, true},
		{Both, Person, true, true, false},
		{Both, Project, false, true, false},
	} {
		for name, want := range map[string]bool{"nothing": tc.nothing, "this address": tc.this, "another": tc.another} {
			if got := MaySend(a, tc.address, Secret{Value: "s", Owner: tc.secret, Beside: beside[name]}); got != want {
				t.Errorf("address of %d, secret of %d beside %s: %v", tc.address, tc.secret, name, got)
			}
		}
		if MaySend(a, tc.address, Secret{Owner: tc.secret}) {
			t.Errorf("an empty secret is sent")
		}
	}
}

func TestChoose_TakesTheNextThatMayGo(t *testing.T) {
	theirs := Secret{Value: "p", Owner: Project}
	elsewhere := Secret{Value: "e", Owner: Person, Beside: "https://b.invalid"}
	mine := Secret{Value: "m", Owner: Person}
	got, withheld := Choose("https://a.invalid", Person, theirs, Secret{}, elsewhere, mine)
	if got != mine || len(withheld) != 2 {
		t.Errorf("chose %+v, withheld %+v", got, withheld)
	}
}
