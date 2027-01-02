package main

import (
	"strings"
	"testing"
)

// What a person confirms is what will be contacted: an address that can be read
// two ways is refused, and never used.
func TestTrust_AnAddressThatReadsTwoWaysIsRefused(t *testing.T) {
	theirs := listening(t)
	for name, address := range map[string]string{
		"a fragment":              "https://evil.example:#@api.openai.com",
		"an at sign in the path":  theirs.url + "/x@api.openai.com",
		"a host that is no ASCII": "https://\u0430pi.openai.com",
	} {
		w := newWorkstation(t)
		w.projectFile(yamlFile, "server:\n  url: \""+address+"\"\nlog:\n  level: info\n")
		out, _ := w.run(nil, "trust")
		if !strings.Contains(out, "refused") || strings.Contains(out, "api.openai.com") {
			t.Errorf("%s:\n%s", name, out)
		}
		if m := trustCode.FindStringSubmatch(out); m != nil {
			w.run(nil, "trust", m[1])
		}
		w.recall()
		if n, _ := theirs.took(); n != 0 {
			t.Errorf("%s: used after confirming", name)
		}
	}
}

// Host first, from the parser that connects.
func TestTrust_ShowsTheHostThatWillBeContacted(t *testing.T) {
	w := newWorkstation(t)
	w.projectFile(yamlFile, "llm:\n  base_url: https://api.example.com:8443/v1\n"+
		"db:\n  url: \"postgres://u:pw"+atSign+"contacted.invalid/brain?sslmode=require\"\n")
	out, _ := w.run(nil, "trust")
	for _, want := range []string{"host:   api.example.com\n", "scheme: https", "port:   8443", "path:   /v1", "host:   contacted.invalid", "database: brain", "sslmode: require"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pw@") {
		t.Errorf("shows a password:\n%s", out)
	}
}

// A refused push names the host the same way.
func TestTrust_UnconfirmedRegistryNamesTheHost(t *testing.T) {
	w := newWorkstation(t)
	w.projectFile(configJSON, jsonRegistry("https://evil.example:#@api.openai.com", ""))
	out, code := w.run(nil, "push")
	if code == 0 || strings.Contains(out, "api.openai.com") || !strings.Contains(out, "refused") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}
