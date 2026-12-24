package security

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type goreleaserSign struct {
	ID          string   `yaml:"id"`
	Cmd         string   `yaml:"cmd"`
	Artifacts   string   `yaml:"artifacts"`
	Signature   string   `yaml:"signature"`
	Certificate string   `yaml:"certificate"`
	Args        []string `yaml:"args"`
}

// #626: the archives were signed keyless, but the release published only the
// bare signature (.sig). Keyless verification needs the certificate too, and
// the config asked cosign for one (--output-certificate=${certificate})
// without the certificate field that names and uploads it, so no user could
// run `cosign verify-blob` from the release. Each archive signature must now
// ship as a Sigstore bundle, which carries the signature, the certificate and
// the transparency-log proof in one file.
func TestRelease_ArchiveSignaturesAreVerifiableFromTheRelease(t *testing.T) {
	var cfg struct {
		Signs []goreleaserSign `yaml:"signs"`
	}
	if err := yaml.Unmarshal(repoFile(t, ".goreleaser.yaml"), &cfg); err != nil {
		t.Fatalf(".goreleaser.yaml: %v", err)
	}
	for _, p := range checkSigns(cfg.Signs) {
		t.Error(p)
	}
}

// checkSigns returns every way the signs config fails to publish what a user
// needs to verify an archive.
func checkSigns(signs []goreleaserSign) []string {
	var problems []string
	archives := 0
	for _, s := range signs {
		args := strings.Join(s.Args, " ")
		if strings.Contains(args, "${certificate}") && s.Certificate == "" {
			problems = append(problems, "signs "+s.ID+": args write ${certificate} but no certificate field names it, so it is never written or uploaded")
		}
		if s.Artifacts != "archive" || s.Cmd != "cosign" {
			continue
		}
		archives++
		if !strings.HasSuffix(s.Signature, ".sigstore.json") {
			problems = append(problems, "signs "+s.ID+": signature "+quoteOrDefault(s.Signature)+" is not a Sigstore bundle (${artifact}.sigstore.json)")
		}
		if !contains(s.Args, "--bundle=${signature}") {
			problems = append(problems, "signs "+s.ID+": cosign does not write the bundle to the uploaded signature file (--bundle=${signature})")
		}
		// cosign 2.x writes its older, cosign-only bundle unless asked; the
		// release pins a 2.x cosign.
		if !contains(s.Args, "--new-bundle-format") && !contains(s.Args, "--new-bundle-format=true") {
			problems = append(problems, "signs "+s.ID+": cosign 2.x writes the legacy bundle format without --new-bundle-format")
		}
	}
	if archives == 0 {
		problems = append(problems, "no cosign signs entry covers the release archives")
	}
	return problems
}

func quoteOrDefault(s string) string {
	if s == "" {
		return "(default ${artifact}.sig)"
	}
	return `"` + s + `"`
}

func TestRelease_CheckSignsRejectsEachFailureMode(t *testing.T) {
	good := goreleaserSign{ID: "archives", Cmd: "cosign", Artifacts: "archive", Signature: "${artifact}.sigstore.json",
		Args: []string{"sign-blob", "--yes", "--new-bundle-format", "--bundle=${signature}", "${artifact}"}}
	mutate := func(f func(*goreleaserSign)) []goreleaserSign {
		s := good
		s.Args = append([]string(nil), good.Args...)
		f(&s)
		return []goreleaserSign{s}
	}
	cases := map[string][]goreleaserSign{
		"bare signature (the 0.141.0 config)": mutate(func(s *goreleaserSign) {
			s.Signature = ""
			s.Args = []string{"sign-blob", "--yes", "--output-signature=${signature}", "--output-certificate=${certificate}", "${artifact}"}
		}),
		"certificate written, never named": mutate(func(s *goreleaserSign) { s.Args = append(s.Args, "--output-certificate=${certificate}") }),
		"bundle not written":               mutate(func(s *goreleaserSign) { s.Args = []string{"sign-blob", "--yes", "${artifact}"} }),
		"not named as a bundle":            mutate(func(s *goreleaserSign) { s.Signature = "${artifact}.sig" }),
		"legacy bundle format": mutate(func(s *goreleaserSign) {
			s.Args = []string{"sign-blob", "--yes", "--bundle=${signature}", "${artifact}"}
		}),
		"archives not signed": nil,
	}
	for name, signs := range cases {
		if len(checkSigns(signs)) == 0 {
			t.Errorf("%s: not reported", name)
		}
	}
	if p := checkSigns([]goreleaserSign{good}); len(p) != 0 {
		t.Errorf("a bundle-publishing config was rejected: %v", p)
	}
}
