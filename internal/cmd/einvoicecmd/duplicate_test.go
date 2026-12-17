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
