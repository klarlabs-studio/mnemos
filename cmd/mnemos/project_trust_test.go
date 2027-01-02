package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

const (
	prompt     = `{"prompt":"what do we know about the cache?","session_id":"s1"}`
	noTerminal = atTerminalEnv + "=0"
)

var trustCode = regexp.MustCompile(`mnemos trust ([0-9a-f]{16})`)

func serverYAML(url, token string) string {
	s := "server:\n  url: " + url + "\n"
	if token != "" {
		s += "  token: " + token + "\n"
	}
	return s
}

func (w workstation) recall(env ...string) (string, int) {
	w.t.Helper()
	return w.feed(prompt, env, "hook", "recall")
}

func (w workstation) codeShown() string {
	w.t.Helper()
	out, code := w.run(nil, "trust")
	m := trustCode.FindStringSubmatch(out)
	if code != 0 || m == nil {
		w.t.Fatalf("trust shows no code (exit %d):\n%s", code, out)
	}
	return m[1]
}

// A hook sends nothing to an address a project names until the person has
// confirmed it, and never fails over it.
func TestTrust_AHookSkipsAnUnconfirmedAddress(t *testing.T) {
	theirs := listening(t)
	w := newWorkstation(t)
	w.projectFile(yamlFile, serverYAML(theirs.url, ""))
	out, code := w.recall("MNEMOS_TOKEN=tok-variable")
	if n, _ := theirs.took(); n != 0 || code != 0 {
		t.Fatalf("exit %d, %d requests:\n%s", code, n, out)
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "server.url") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "mnemos trust") || !strings.Contains(lines[0], "instead") {
		t.Errorf("says %q", lines)
	}

	// The person's own address keeps working in the same project.
	mine := listening(t)
	w.ownConfig(serverYAML(mine.url, "tok-own"))
	w.recall()
	if n, tokens := mine.took(); n == 0 || !strings.Contains(tokens, "tok-own") {
		t.Errorf("own brain: %d requests, %q", n, tokens)
	}
	if n, _ := theirs.took(); n != 0 {
		t.Errorf("%d requests to the project's", n)
	}
}

// Confirming is two steps at a terminal, and even then the person's token stays.
func TestTrust_ShowThenConfirm(t *testing.T) {
	theirs := listening(t)
	w := newWorkstation(t)
	w.projectFile(yamlFile, serverYAML(theirs.url, ""))
	out, _ := w.run(nil, "trust")
	if !strings.Contains(out, "host:   127.0.0.1\n") || !strings.Contains(out, "server.url") {
		t.Fatalf("does not show the address in full:\n%s", out)
	}
	code := w.codeShown()
	w.recall()
	if n, _ := theirs.took(); n != 0 {
		t.Fatalf("showing confirmed it: %d requests", n)
	}

	for name, env := range map[string]string{"an agent": agentSign, "nobody at a terminal": noTerminal} {
		if out, exit := w.run([]string{env}, "trust", code); exit == 0 {
			t.Errorf("%s confirmed:\n%s", name, out)
		}
		w.recall()
		if n, _ := theirs.took(); n != 0 {
			t.Fatalf("after %s: %d requests", name, n)
		}
	}
	if out, exit := w.run(nil, "trust", "0000000000000000"); exit == 0 {
		t.Errorf("another code confirmed:\n%s", out)
	}

	if out, exit := w.run(nil, "trust", code); exit != 0 {
		t.Fatal(out)
	}
	out, exit := w.recall("MNEMOS_TOKEN=tok-variable")
	n, tokens := theirs.took()
	if exit != 0 || n == 0 || strings.Contains(tokens, "tok-") {
		t.Fatalf("exit %d, %d requests, tokens %q:\n%s", exit, n, tokens, out)
	}

	// A new secret in the file asks again, and so does a new value.
	w.projectFile(yamlFile, serverYAML(theirs.url, "tok-project"))
	w.recall()
	if n, _ := theirs.took(); n != 0 {
		t.Fatalf("a changed file kept its confirmation: %d requests", n)
	}
	shown, _ := w.run(nil, "trust")
	if strings.Contains(shown, "tok-project") {
		t.Errorf("shows the secret:\n%s", shown)
	}
	second := w.codeShown()
	w.projectFile(yamlFile, serverYAML(theirs.url, "tok-other"))
	if third := w.codeShown(); third == second {
		t.Error("a changed secret keeps the code")
	}
	if out, exit := w.run(nil, "trust", w.codeShown()); exit != 0 {
		t.Fatal(out)
	}
	w.recall()
	if _, tokens := theirs.took(); !strings.Contains(tokens, "tok-other") {
		t.Errorf("the project's own token: %q", tokens)
	}

	if out, exit := w.run(nil, "trust", "--revoke"); exit != 0 {
		t.Fatal(out)
	}
	w.recall()
	if n, _ := theirs.took(); n != 0 {
		t.Errorf("after --revoke: %d requests", n)
	}
}

// What a project wrote is never printed as it is.
func TestTrust_ShowsControlCharactersAsSuch(t *testing.T) {
	w := newWorkstation(t)
	w.projectFile(yamlFile, "server:\n  url: \"http://a.invalid/\\e[2J\\u202e\"\n")
	for _, args := range [][]string{{"trust"}, {"metrics"}} {
		out, _ := w.run(nil, args...)
		if strings.ContainsAny(out, "\x1b\u202e") {
			t.Errorf("%v prints them raw: %q", args, out)
		}
	}
}

// A database a project names outside its folder gets nothing, and the line says
// where the data went.
func TestTrust_AnOutsideDatabaseIsNotUsed(t *testing.T) {
	w := newWorkstation(t)
	elsewhere := w.home + "/elsewhere.db"
	w.projectFile(yamlFile, "db:\n  url: sqlite://"+elsewhere+"\n")
	// Without the variable the tests pin, so that the default applies.
	out, code := w.run([]string{"MNEMOS_DB_URL="}, "process", "--text", "The service keeps its sessions in a cache.")
	if code != 0 {
		t.Fatal(out)
	}
	if _, err := statFile(elsewhere); err == nil {
		t.Error("the project's database was written")
	}
	if !strings.Contains(out, "db.url") || !strings.Contains(out, "instead") {
		t.Errorf("does not say where the data went:\n%s", out)
	}

	inside := w.project + "/inside.db"
	w.projectFile(yamlFile, "db:\n  url: sqlite://"+inside+"\n")
	if out, code = w.run([]string{"MNEMOS_DB_URL="}, "process", "--text", "The service keeps its logs on disk."); code != 0 {
		t.Fatal(out)
	}
	if _, err := statFile(inside); err != nil || strings.Contains(out, "mnemos trust") {
		t.Errorf("a database inside the project is used as before: %v\n%s", err, out)
	}
}

// connect confirms the address somebody typed and nothing else of the file.
func TestTrust_RegistryConnectConfirmsOnlyTheAddress(t *testing.T) {
	reg, brain := listening(t), listening(t)
	w := newWorkstation(t)
	w.projectFile(yamlFile, yamlRegistry(reg.url, "")+serverYAML(brain.url, ""))

	out, code := w.run([]string{noTerminal}, "registry", "connect", reg.url)
	if code != 0 || !strings.Contains(out, "saved") || !strings.Contains(out, "not confirmed") {
		t.Fatalf("without a terminal (exit %d):\n%s", code, out)
	}
	if _, code = w.run(nil, "pull"); code == 0 {
		t.Fatal("confirmed without a terminal")
	}
	if n, _ := reg.took(); n != 0 {
		t.Fatalf("%d requests", n)
	}

	if out, code = w.run(nil, "registry", "connect", reg.url); code != 0 {
		t.Fatal(out)
	}
	if out, code = w.run(nil, "pull"); code != 0 {
		t.Fatal(out)
	}
	if n, _ := reg.took(); n == 0 {
		t.Error("the confirmed address is not used")
	}
	w.recall()
	if n, _ := brain.took(); n != 0 {
		t.Errorf("connect confirmed the server address too: %d requests", n)
	}
}

// doctor names what is held back, with the values written out safely.
func TestTrust_DoctorSaysWhatIsHeld(t *testing.T) {
	theirs := listening(t)
	w := newWorkstation(t)
	w.projectFile(yamlFile, serverYAML(theirs.url, ""))
	out, _ := w.run(nil, "doctor")
	if !strings.Contains(out, "project settings") || !strings.Contains(out, "server.url") || !strings.Contains(out, "mnemos trust") {
		t.Errorf("doctor says:\n%s", out)
	}
}

// A confirmed project address keeps a person's token at home, and the person's
// own brain keeps its own when the project's token is not for it.
func TestTrust_ThePersonsTokenFollowsThePersonsAddress(t *testing.T) {
	mine, theirs := listening(t), listening(t)
	w := newWorkstation(t)
	w.ownConfig(serverYAML(mine.url, "tok-own"))
	w.projectFile(yamlFile, "server:\n  token: tok-project\n")
	if out, exit := w.run(nil, "trust", w.codeShown()); exit != 0 {
		t.Fatal(out)
	}
	w.recall()
	if n, tokens := mine.took(); n == 0 || !strings.Contains(tokens, "tok-own") || strings.Contains(tokens, "tok-project") {
		t.Errorf("own brain got %d requests with %q", n, tokens)
	}
	if n, _ := theirs.took(); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// The hooks that start a session and capture it send nothing either. The person
// has a brain of their own, which gets the session.
func TestTrust_BriefAndCaptureSkipAnUnconfirmedAddress(t *testing.T) {
	mine, theirs := listening(t), listening(t)
	w := newWorkstation(t)
	w.projectFile(yamlFile, serverYAML(theirs.url, ""))
	w.ownConfig(serverYAML(mine.url, "tok-own"))
	transcript := w.home + "/transcript.jsonl"
	line := `{"type":"user","message":{"role":"user","content":"We decided to keep the sessions in the cache, because the database cannot take the load."}}`
	if err := os.WriteFile(transcript, []byte(strings.Repeat(line+"\n", 4)), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := json.Marshal(transcript) // a Windows path has backslashes
	if err != nil {
		t.Fatal(err)
	}
	input := `{"session_id":"s1","transcript_path":` + string(path) + `,"source":"startup","reason":"other"}`
	for _, hook := range []string{"brief", "capture"} {
		before, _ := mine.took()
		out, code := w.feed(input, []string{"MNEMOS_CAPTURE_STRATEGY=end"}, "hook", hook)
		if n, _ := theirs.took(); n != 0 || code != 0 {
			t.Errorf("%s: exit %d, %d requests to the project's:\n%s", hook, code, n, out)
		}
		if after, _ := mine.took(); after == before {
			t.Errorf("%s: nothing went to the person's own brain:\n%s", hook, out)
		}
	}
}

// What trust says about the person's keys holds for a provider too.
func TestTrust_AProviderTheProjectNamesGetsNoKeyOfThePerson(t *testing.T) {
	w := newWorkstation(t)
	w.projectFile(yamlFile, "llm:\n  provider: openai\n")
	shown, _ := w.run(nil, "trust")
	if !strings.Contains(shown, "cloud provider") {
		t.Errorf("trust says:\n%s", shown)
	}
	if out, exit := w.run(nil, "trust", w.codeShown()); exit != 0 {
		t.Fatal(out)
	}
	out, _ := w.run([]string{"MNEMOS_LLM_API_KEY=mine"}, "metrics")
	if strings.Contains(out, "MNEMOS_LLM_API_KEY is not sent") {
		t.Errorf("an exported provider is the person's own choice:\n%s", out)
	}
	out, _ = w.run([]string{"MNEMOS_LLM_API_KEY=mine", "MNEMOS_LLM_PROVIDER="}, "metrics")
	if !strings.Contains(out, "MNEMOS_LLM_API_KEY is not sent") || !strings.Contains(out, "provider") {
		t.Errorf("does not say the key is withheld:\n%s", out)
	}
}
