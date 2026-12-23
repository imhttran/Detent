package github

import "testing"

func TestParseRefAndHelpers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw        string
		repository string
		number     int
		str        string
	}{
		{"imhttran/Detent#15", "imhttran/Detent", 15, "imhttran/Detent#15"},
		{"  imhttran/Detent#15  ", "imhttran/Detent", 15, "imhttran/Detent#15"},
		{"https://github.com/imhttran/Detent/issues/42", "imhttran/Detent", 42, "imhttran/Detent#42"},
		{"Owner-1/repo.name_2#7", "Owner-1/repo.name_2", 7, "Owner-1/repo.name_2#7"},
	}
	for _, tc := range cases {
		ref, err := ParseRef(tc.raw)
		if err != nil {
			t.Fatalf("ParseRef(%q): %v", tc.raw, err)
		}
		if ref.Repository() != tc.repository || ref.Number != tc.number || ref.String() != tc.str {
			t.Fatalf("ParseRef(%q) = %+v; repo=%q number=%d string=%q", tc.raw, ref, ref.Repository(), ref.Number, ref.String())
		}
		if ref.URL() != "https://github.com/"+tc.repository+"/issues/"+tc.str[len(tc.repository)+1:] {
			t.Fatalf("unexpected URL %q", ref.URL())
		}
		if ref.APIPath() != "/repos/"+tc.repository+"/issues/"+tc.str[len(tc.repository)+1:] {
			t.Fatalf("unexpected API path %q", ref.APIPath())
		}
		if err := ref.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
		if ref.IsZero() {
			t.Fatalf("parsed ref reported zero")
		}
	}

	invalid := []string{
		"", "15", "imhttran/Detent", "imhttran/Detent#", "#15", "imhttran#15",
		"imhttran/Detent#0", "imhttran/Detent#01", "imhttran/Detent#-1", "imhttran/Detent#abc",
		"bad owner/repo#1", "owner repo/Detent#1", "owner/../repo#1", "owner/repo#1#2",
		"http://github.com/imhttran/Detent/issues/15", "https://github.com/imhttran/Detent/pulls/15",
		"https://github.com/imhttran/Detent/issues/15/extra", "https://github.com/imhttran/Detent/issues/15?x=1",
		"https://gitlab.com/imhttran/Detent/issues/15", "owner/Detent#1 2", "owner--bad/Detent#1",
	}
	for _, raw := range invalid {
		if _, err := ParseRef(raw); err == nil {
			t.Fatalf("ParseRef(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestNewRefAndEquality(t *testing.T) {
	t.Parallel()
	ref, err := NewRef("imhttran/Detent", 15)
	if err != nil {
		t.Fatal(err)
	}
	if ref.String() != "imhttran/Detent#15" {
		t.Fatalf("ref = %s", ref)
	}
	if _, err := NewRef("imhttran", 15); err == nil {
		t.Fatalf("NewRef accepted missing repo")
	}
	if _, err := NewRef("imhttran/Detent", 0); err == nil {
		t.Fatalf("NewRef accepted zero number")
	}
	if _, err := NewRef("imhttran/Detent", -3); err == nil {
		t.Fatalf("NewRef accepted negative number")
	}
	other := Ref{Owner: "IMHTTRAN", Repo: "detent", Number: 15}
	if !ref.Equal(other) {
		t.Fatalf("expected case-insensitive equality")
	}
	if ref.Equal(Ref{Owner: "imhttran", Repo: "Detent", Number: 16}) {
		t.Fatalf("different numbers compared equal")
	}
	if err := (Ref{}).Validate(); err == nil {
		t.Fatalf("zero ref validated")
	}
	if !(Ref{}).IsZero() {
		t.Fatalf("zero ref not zero")
	}
}
