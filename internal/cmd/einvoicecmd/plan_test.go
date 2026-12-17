package einvoicecmd_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// sameSupplierFolder writes n copies of basic-v2025.xml that differ only in
// the invoice number.
func sameSupplierFolder(t *testing.T, n int) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "basic-v2025.xml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for i := 1; i <= n; i++ {
		x := bytes.Replace(data, []byte("<Numero>29/2025</Numero>"), []byte(fmt.Sprintf("<Numero>%d/2025</Numero>", i)), 1)
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("inv-%02d.xml", i)), x, 0o600)
	}
	return dir
}

func (f *fakeFIC) countPath(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Path == path {
			n++
		}
	}
	return n
}

func TestCounterpartyLookupsAreCachedAcrossFiles(t *testing.T) {
	e, f := newEnv(t)
	r := e.Run("einvoice", "import", sameSupplierFolder(t, 20), "--company-id", "123", "--dry-run", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	rep := parseReport(t, r)
	if rep.Summary["planned"] != 20 {
		t.Fatalf("summary: %v", rep.Summary)
	}
	// No existing client: the three searches (VAT number, two name tokens)
	// run once for the whole folder, not once per file.
	if n := f.countPath("/c/123/entities/clients"); n != 3 {
		t.Errorf("client searches: %d, want 3", n)
	}
	if f.count() != 6 {
		t.Errorf("requests: %d, want 6", f.count())
	}
}

func TestAnExactVATMatchStopsTheLookup(t *testing.T) {
	e, f := newEnv(t)
	f.clients = `{"data":[{"id":42,"name":"Cliente Demo S.p.A.","vat_number":"IT09876543210"}]}`
	r := e.Run("einvoice", "import", sameSupplierFolder(t, 20), "--company-id", "123", "--dry-run", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	for _, it := range parseReport(t, r).Items {
		if it.MatchedEntity["id"] != 42.0 || it.MatchedEntity["type"] != "client" {
			t.Fatalf("%s matched %v", it.File, it.MatchedEntity)
		}
	}
	f.mu.Lock()
	var searches []string
	for _, rq := range f.requests {
		if rq.Path == "/c/123/entities/clients" {
			searches = append(searches, rq.Query)
		}
	}
	f.mu.Unlock()
	if len(searches) != 1 || searches[0] != "vat_number = 'IT09876543210'" {
		t.Errorf("searches: %q", searches)
	}
}

func TestSameVATWithAnotherNameIsScoredAgain(t *testing.T) {
	// Both fixtures have buyer VAT IT09876543210 but different names: the
	// cached VAT search must not hide the name each file carries.
	e, f := newEnv(t)
	f.clients = `{"data":[{"id":42,"name":"Cliente Demo S.p.A.","vat_number":"IT09876543210"}]}`
	r := e.Run("einvoice", "import", folder(t, "basic-v2025.xml", "advanced-features.xml"), "--company-id", "123", "--dry-run", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	for _, it := range parseReport(t, r).Items {
		if it.MatchedEntity["id"] != 42.0 {
			t.Errorf("%s matched %v", it.File, it.MatchedEntity)
		}
	}
	if n := f.countPath("/c/123/entities/clients"); n != 1 {
		t.Errorf("client searches: %d, want 1", n)
	}
}

func TestSetupCallsRunConcurrently(t *testing.T) {
	e, f := newEnv(t)
	// Each setup call waits until the other two have arrived: run one after
	// the other they would time out.
	var wg sync.WaitGroup
	wg.Add(3)
	var mu sync.Mutex
	timedOut := []string{}
	f.onRequest = func(path string) {
		switch path {
		case "/c/123/settings/vat_types", "/c/123/settings/payment_methods", "/user/companies":
		default:
			return
		}
		wg.Done()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			mu.Lock()
			timedOut = append(timedOut, path)
			mu.Unlock()
		}
	}
	r := e.Run("einvoice", "import", fixturePath(t, "basic-v2025.xml"), "--company-id", "123", "--dry-run", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	if len(timedOut) != 0 {
		t.Errorf("setup calls ran one after the other: %v waited alone", timedOut)
	}
}
