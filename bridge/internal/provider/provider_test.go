package provider

import (
	"strings"
	"testing"
)

func TestSanitizeRelPath(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"out.png", "out.png", true},
		{"runs/2026-11-20/x/out.png", "runs/2026-11-20/x/out.png", true},
		{"a/b/../c.png", "a/c.png", true},
		{"", "", false},
		{"..", "", false},
		{"../evil.png", "", false},
		{"runs/../../etc/passwd", "", false},
		{"/etc/passwd", "", false},
		{"..\\evil.png", "", false},
		{"C:\\temp\\evil.png", "", false},
		{"C:/temp/evil.png", "", false},
		{"./out.png", "out.png", true},
	}
	for _, c := range cases {
		got, ok := SanitizeRelPath(c.in)
		if ok != c.wantOK {
			t.Errorf("SanitizeRelPath(%q) ok = %v, want %v", c.in, ok, c.wantOK)
			continue
		}
		if ok && got != c.want {
			t.Errorf("SanitizeRelPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCapNamePattern(t *testing.T) {
	valid := []string{"comfy.generate", "ab", "host-x_1.y", strings.Repeat("a", 64)}
	invalid := []string{"", "a", "Comfy", "1abc", "-abc", "a b", strings.Repeat("a", 65)}
	for _, n := range valid {
		if !ValidCapName(n) {
			t.Errorf("ValidCapName(%q) = false, want true", n)
		}
	}
	for _, n := range invalid {
		if ValidCapName(n) {
			t.Errorf("ValidCapName(%q) = true, want false", n)
		}
	}
}

// T-055 unit: the stringified-list shape detector. The field shapes
// (dockerlog.txt: the exec ran retries against a head that was NEVER a
// program — `['python'` instead of python) qualify; quoted PAYLOAD inside
// a clean command (`echo "a, b"`, a JSON object argument, a jq filter)
// stays executable — the guard must not break real commands.
func TestStringifiedListDetector(t *testing.T) {
	// Matches use raw strings: every backslash below is one literal
	// Windows path backslash in the command value.
	matches := []string{
		// Python repr of a list — the dockerlog field form.
		`['python', 'scripts\systeminfo.py']`,
		// JSON list that arrived as a string.
		`["python", "scripts\systeminfo.py"]`,
		// Double-stringified: the escapes ride along.
		`[\"python\", \"scripts\tool.py\"]`,
		`"['python', \"scripts\tool.py\"]"`,
		// Bracketless quoted-element lists (repr brackets stripped).
		`"a", "b"`,
		`'a', 'b'`,
	}
	for _, text := range matches {
		if !StringifiedListShape(text) {
			t.Errorf("StringifiedListShape(%q) = false, want true", text)
		}
		if !StringifiedList([]string{text}) {
			t.Errorf("StringifiedList(%q) = false, want true (single element)", text)
		}
	}
	// The comma-split transport form: the bracket head survives in
	// element 0, later elements carry quote residue only.
	if !StringifiedList([]string{"['python',", `'scripts\x.py']`}) {
		t.Error("StringifiedList(comma-split repr) = false, want true")
	}
	clean := [][]string{
		{"python", `scripts\systeminfo.py`},
		{"cmd", "/c", `scripts\tool.bat`},
		{"powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", `scripts\tool.ps1`},
		{"sh", "-c", `echo "a, b"`}, // comma INSIDE one quoted payload token
		{"--json"},                  // no quotes at all
		{`{"a": "b", "c": "d"}`},    // JSON object argument: quote-colon signature
		{`{"cmd": "x"}`},            // single-key JSON object is payload too
		{`jq ["a", "b"]`},           // payload bracket list AFTER the program name
	}
	for _, argv := range clean {
		if StringifiedList(argv) {
			t.Errorf("StringifiedList(%q) = true, want false (clean argv)", argv)
		}
	}
	// A one-element command shaped like a program line with quoted
	// payload does not qualify (the program head is first); the
	// bracketless bare list does.
	if StringifiedListShape(`echo "a", "b"`) {
		t.Error(`StringifiedListShape("echo a, b payload") = true, want false (payload quoting)`)
	}
}
