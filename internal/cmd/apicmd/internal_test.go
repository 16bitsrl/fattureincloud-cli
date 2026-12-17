package apicmd

import (
	"strings"
	"testing"
)

// Other commands must not pay for decoding the API description.
func TestOperationsAreBuiltOnlyForTheAPICommand(t *testing.T) {
	cases := map[string]bool{
		"":                        false,
		"version":                 false,
		"auth login":              false,
		"--json einvoice send":    false,
		"api":                     true,
		"api list-clients":        true,
		"--json api list-clients": true,
		"--color never api list":  true,
		"help api get-client":     true,
		"help auth":               false,
		"__complete api list-c":   true,
		"__completeNoDesc api":    true,
		"__complete auth":         false,
		"-- api":                  false,
	}
	for line, want := range cases {
		if got := wantsOperations(strings.Fields(line)); got != want {
			t.Errorf("wantsOperations(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestLongValueListsAreShortenedInPlaceholders(t *testing.T) {
	if got := enumPlaceholder([]string{"basic", "detailed", "fic_view"}); got != "basic|detailed|fic_view" {
		t.Errorf("got %q", got)
	}
	long := []string{"invoice", "quote", "proforma", "receipt", "delivery_note", "credit_note"}
	if got := enumPlaceholder(long); got != "invoice|quote|proforma|receipt|..." {
		t.Errorf("got %q", got)
	}
}

func TestNestedFields(t *testing.T) {
	obj := map[string]any{}
	for _, kv := range [][2]string{{"data[name]", "Rossi"}, {"data[address][city]", "Bergamo"}, {"flat", "x"}} {
		if err := setNested(obj, kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	data := obj["data"].(map[string]any)
	if data["name"] != "Rossi" || data["address"].(map[string]any)["city"] != "Bergamo" || obj["flat"] != "x" {
		t.Fatalf("got %v", obj)
	}
	for _, bad := range []string{"data[", "data[]", "data[a]b", "data[name][x]"} {
		if err := setNested(obj, bad, "v"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
