package testdsn

import "testing"

func TestHasNamespace(t *testing.T) {
	for _, tc := range []struct {
		dsn  string
		want bool
	}{
		{"postgres://h:5432/db", false},
		{"postgres://h:5432/db?sslmode=disable", false},
		{"postgres://h:5432/db?namespace=prod", true},
		{"postgres://h:5432/db?sslmode=disable&namespace=prod", true},
		{"mysql://tcp(h:3306)/db?parseTime=true&namespace=prod", true},
		{"mysql://tcp(h:3306)/db?parseTime=true", false},
		{"postgres://h/db?namespaces=x", false},
		{"postgres://h/db?x=%zz&namespace=prod", true},
	} {
		if got := HasNamespace(tc.dsn); got != tc.want {
			t.Errorf("HasNamespace(%q) = %v, want %v", tc.dsn, got, tc.want)
		}
	}
}

func TestWithNamespace(t *testing.T) {
	for _, tc := range []struct{ dsn, want string }{
		{"postgres://h/db", "postgres://h/db?namespace=mnemos_t1"},
		{"postgres://h/db?sslmode=disable", "postgres://h/db?sslmode=disable&namespace=mnemos_t1"},
	} {
		if got := WithNamespace(t, tc.dsn, "mnemos_t1"); got != tc.want {
			t.Errorf("WithNamespace(%q) = %q, want %q", tc.dsn, got, tc.want)
		}
	}
}
