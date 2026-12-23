package main

import "testing"

// The inventory is read-only and repair previews unless --apply is given; an
// argument that would blur the two (an --apply on the inventory, a --list on
// repair) is refused rather than ignored.
func TestParseOrphansArgs(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		want    orphansArgs
		wantErr bool
	}{
		{nil, orphansArgs{}, false},
		{[]string{"--list"}, orphansArgs{list: true}, false},
		{[]string{"repair"}, orphansArgs{repair: true}, false},
		{[]string{"repair", "--apply"}, orphansArgs{repair: true, apply: true}, false},
		{[]string{"--apply"}, orphansArgs{}, true},
		{[]string{"repair", "--list"}, orphansArgs{}, true},
		{[]string{"delete"}, orphansArgs{}, true},
	} {
		got, err := parseOrphansArgs(tc.args)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("parseOrphansArgs(%v) = %+v, %v; want %+v, err=%v", tc.args, got, err, tc.want, tc.wantErr)
		}
	}
}
