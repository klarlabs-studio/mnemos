package sqlite

import "testing"

// The address mnemos builds from a Windows path opens that file.
func TestParseDSN_WindowsPaths(t *testing.T) {
	for raw, want := range map[string]string{
		`sqlite://C:\Users\a\mnemos.db`:          `C:\Users\a\mnemos.db`,
		`sqlite3://C:/x/brain.db?namespace=team`: `C:/x/brain_team.db`,
		`sqlite://\\host\share\brain.db`:         `\\host\share\brain.db`,
		`sqlite:///C:\x\brain.db?namespace=team`: `C:\x\brain_team.db`,
		`sqlite:///C:/Users/a%20b/brain.db`:      `C:/Users/a b/brain.db`,
	} {
		got, err := parseDSNOn("windows", raw)
		if err != nil || got.Path != want {
			t.Errorf("%s: %q, %v, want %q", raw, got.Path, err, want)
		}
	}
	if got, err := parseDSNOn("linux", `sqlite:///C:/x.db`); err != nil || got.Path != `/C:/x.db` {
		t.Errorf("elsewhere: %q, %v", got.Path, err)
	}
	if _, err := parseDSNOn("windows", `sqlite://C:\x.db?namespace=Not-One`); err == nil {
		t.Error("a bad namespace is taken")
	}
}
