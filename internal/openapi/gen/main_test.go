package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/openapi"
)

func TestCommandNamesMatchFic1x(t *testing.T) {
	cases := map[string]string{
		"listIssuedDocuments":        "list-issued-documents",
		"sendEInvoice":               "send-e-invoice",
		"getEInvoiceXml":             "get-e-invoice-xml",
		"uploadF24Attachment":        "upload-f24attachment",
		"ListBinIssuedDocuments":     "list-bin-issued-documents",
		"CreateWebhooksSubscription": "create-webhooks-subscription",
		"getHTTPStatus":              "get-http-status",
		"list_things":                "list-things",
	}
	for in, want := range cases {
		if got := CommandName(in); got != want {
			t.Errorf("CommandName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOptionNames(t *testing.T) {
	cases := map[string]string{
		"company_id":        "company-id",
		"per_page":          "per-page",
		"q":                 "q",
		"fieldset[clients]": "fieldset-clients",
		"filter.name!":      "filtername",
		"documentId":        "document-id",
	}
	for in, want := range cases {
		if got := OptionName(in); got != want {
			t.Errorf("OptionName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The embedded spec.json must be regenerated whenever the YAML changes.
func TestEmbeddedSpecIsUpToDate(t *testing.T) {
	src, err := os.ReadFile("../../../resources/openapi/fattureincloud.yaml")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Generate(src)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, openapi.Raw()) {
		t.Fatal("internal/openapi/spec.json is out of date: run go generate ./internal/openapi")
	}
}

// Every fic 1.x api command keeps its name.
func TestEveryFic1xCommandExists(t *testing.T) {
	data, err := os.ReadFile("testdata/commands-1x.txt")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := openapi.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Fields(string(data)) {
		if spec.Find(name) == nil {
			t.Errorf("1.x command api:%s is missing", name)
		}
	}
}
