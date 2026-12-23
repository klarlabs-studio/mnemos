// Package testdsn builds the DSNs of tests that run against a live database
// server (TEST_POSTGRES_DSN, TEST_MYSQL_DSN). Only tests import it.
package testdsn

import (
	"net/url"
	"strings"
	"testing"
)

// WithNamespace returns dsn scoped to the throwaway namespace ns, the schema
// (Postgres) or database (MySQL) a test creates, writes and drops.
//
// It fails the test when dsn already names a namespace. The store's DSN
// parsers take the first namespace value, so appending a second one would
// leave the test writing into the namespace the DSN already named, an
// existing one, and its cleanup dropping it.
func WithNamespace(tb testing.TB, dsn, ns string) string {
	tb.Helper()
	if HasNamespace(dsn) {
		tb.Fatalf("the test DSN already names a namespace; a test would write into it and drop it, not a throwaway one. Remove namespace= from the DSN")
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "namespace=" + url.QueryEscape(ns)
}

// HasNamespace reports whether dsn's query names a namespace.
func HasNamespace(dsn string) bool {
	_, query, ok := strings.Cut(dsn, "?")
	if !ok {
		return false
	}
	vals, err := url.ParseQuery(query)
	if err != nil {
		// Unparseable: judge by the text rather than miss a namespace.
		return strings.Contains(query, "namespace=")
	}
	_, has := vals["namespace"]
	return has
}
