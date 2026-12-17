package einvoicecmd_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheSameInvoiceTwiceInOneRunIsImportedOnce(t *testing.T) {
	e, f := newEnv(t)
	dir := folder(t, "basic-v2025.xml", "basic-v2025.xml.p7m")
	data, _ := os.ReadFile(filepath.Join("testdata", "basic-v2025.xml"))
	os.WriteFile(filepath.Join(dir, "copy-of-basic.xml"), data, 0o600)

	r := e.Run("einvoice", "import", dir, "--company-id", "123", "--yes", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	rep := parseReport(t, r)
	if rep.Summary["completed"] != 1 || rep.Summary["skipped"] != 2 {
		t.Errorf("summary: %v", rep.Summary)
	}
	for _, it := range rep.Items {
		switch it.File {
		case "basic-v2025.xml":
			if it.Outcome != "completed" {
				t.Errorf("first copy: %+v", it)
			}
		default:
			msg, _ := it.Error["message"].(string)
			if it.Outcome != "skipped" || it.Error["kind"] != "duplicate" || !strings.Contains(msg, "basic-v2025.xml") {
				t.Errorf("%s: %+v", it.File, it)
			}
		}
	}
	creates := 0
	for _, w := range f.writes() {
		if w.Path == "/c/123/issued_documents" {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("created %d times", creates)
	}

	// The plan says which file it repeats.
	r = e.Run("einvoice", "import", dir, "--company-id", "123", "--dry-run")
	if r.Code != 0 || !strings.Contains(r.Stdout, "Same document as basic-v2025.xml") {
		t.Errorf("human plan: %+v", r)
	}
}

func TestDifferentNumbersAreNotDuplicates(t *testing.T) {
	e, _ := newEnv(t)
	r := e.Run("einvoice", "import", sameSupplierFolder(t, 2), "--company-id", "123", "--dry-run", "--json")
	if rep := parseReport(t, r); r.Code != 0 || rep.Summary["planned"] != 2 {
		t.Errorf("got %+v", r)
	}
}

// copyWith writes a copy of basic-v2025.xml with old replaced by new.
func copyWith(t *testing.T, dir, name, old, new string) {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join("testdata", "basic-v2025.xml"))
	if !strings.Contains(string(data), old) {
		t.Fatalf("%q not in the test file", old)
	}
	os.WriteFile(filepath.Join(dir, name), []byte(strings.Replace(string(data), old, new, 1)), 0o600)
}

// Final review C15: the buyer's optional tax code on only one of two copies
// made them two documents, and both were created.
func TestACopyWithTheBuyersTaxCodeIsStillADuplicate(t *testing.T) {
	e, f := newEnv(t)
	dir := folder(t, "basic-v2025.xml")
	copyWith(t, dir, "copy.xml", "</IdFiscaleIVA>\n        <Anagrafica>\n          <Denominazione>Cliente Demo", "</IdFiscaleIVA>\n        <CodiceFiscale>09876543210</CodiceFiscale>\n        <Anagrafica>\n          <Denominazione>Cliente Demo")
	r := e.Run("einvoice", "import", dir, "--company-id", "123", "--yes", "--json")
	rep := parseReport(t, r)
	if r.Code != 0 || rep.Summary["completed"] != 1 || rep.Summary["skipped"] != 1 {
		t.Fatalf("got %+v", r)
	}
	creates := 0
	for _, w := range f.writes() {
		if w.Path == "/c/123/issued_documents" {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("created %d times", creates)
	}
}

// Final review C15: copies with the same number, date and counterparty that
// disagree on something else are both held for review, not both imported.
func TestCopiesThatDisagreeAreHeldForReview(t *testing.T) {
	e, f := newEnv(t)
	dir := folder(t, "basic-v2025.xml")
	copyWith(t, dir, "other-total.xml", "<ImportoTotaleDocumento>122.00<", "<ImportoTotaleDocumento>244.00<")
	r := e.Run("einvoice", "import", dir, "--company-id", "123", "--yes", "--json")
	rep := parseReport(t, r)
	if rep.Summary["completed"] != 0 || len(f.writes()) != 0 {
		t.Fatalf("got %+v, writes %v", r, f.writes())
	}
	for _, it := range rep.Items {
		msg, _ := it.Error["message"].(string)
		if it.Outcome != "skipped" || it.Error["kind"] != "review_needed" || !strings.Contains(msg, "total") {
			t.Errorf("%s: %+v", it.File, it)
		}
	}
}
