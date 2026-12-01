package core

import "testing"

func TestNormPath(t *testing.T) {
	ok := map[string]string{
		"/CPD1//STUDY01/./CSR/adsl.sas": "CPD1/STUDY01/CSR/adsl.sas",
		`CPD1\adam\adsl.sas`:            "CPD1/adam/adsl.sas",
		"":                              "",
		"programs/t_14.1.1.sas":         "programs/t_14.1.1.sas",
		"a/willow~x.sas":                "a/willow~x.sas",
		"études/ae.sas":                 "études/ae.sas",
	}
	for in, want := range ok {
		got, err := NormPath(in)
		if err != nil || got != want {
			t.Errorf("NormPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"../x", "a/.willow/config.json", "a/.WILLOW", "C:/x.sas", "a/aux.sas", "a/CON",
		"a/b.", "a/b ", "a/b?c", "a/\x01b", "a/com1.txt",
		// 8.3 short names of .willow, HFS+-ignorable and bidi characters,
		// invalid UTF-8 and the rarer Windows device names
		"WILLOW~1/config.json", "a/willow~2", ".wil\u200clow/manifest.json", "a/t_ae\u202egol.sas",
		"a/\xff.sas", "a/COM\u00b9.sas", "a/conin$", "a/x\u2066y.sas", "a/x\u061cy.sas"} {
		if _, err := NormPath(bad); err == nil {
			t.Errorf("NormPath(%q) accepted a non-portable path", bad)
		}
	}
}

func TestCanonicalDoesNotEscapeMacros(t *testing.T) {
	if got := string(Canonical(map[string]string{"m": "&trt <x>"})); got != `{"m":"&trt <x>"}` {
		t.Fatalf("got %s", got)
	}
}
