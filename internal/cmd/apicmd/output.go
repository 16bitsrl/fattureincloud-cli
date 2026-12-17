package apicmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"

	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// outputOptions are the output flags of every API command.
type outputOptions struct {
	jq         string
	yaml       bool
	minify     bool
	headers    bool
	outputHTML bool

	// write is set for requests that change something: an answer that cannot
	// be printed must then never suggest sending the request again.
	write bool

	query *gojq.Code
}

func (o *outputOptions) register(cmd *cobra.Command, _ bool) {
	f := cmd.Flags()
	f.StringVar(&o.jq, "jq", "", "Filter the JSON answer with a jq `expression`, e.g. '.data[].id' (strings raw, as JSON with --json)")
	f.BoolVar(&o.minify, "minify", false, "Print compact JSON, also on a terminal")
	f.BoolVar(&o.yaml, "yaml", false, "Print the answer as YAML (not with --json)")
	f.BoolVarP(&o.headers, "headers", "H", false, "Print the HTTP status and response headers before the body (not with --json)")
	f.BoolVar(&o.outputHTML, "output-html", false, "Print the body of HTML answers too")
	_ = cmd.RegisterFlagCompletionFunc("jq", cobra.NoFileCompletions)
}

// validate checks the output flags and compiles --jq before anything is
// sent.
func (o *outputOptions) validate(a *app.App) error {
	if a.JSON && (o.yaml || o.headers) {
		return app.UsageError("Use --json alone, or --yaml / --headers without --json.", "--json cannot be combined with --yaml or --headers.")
	}
	if o.jq != "" && o.yaml {
		return app.UsageError("Use either --jq or --yaml.", "--jq cannot be combined with --yaml.")
	}
	if o.jq == "" {
		return nil
	}
	q, err := gojq.Parse(o.jq)
	if err != nil {
		return app.UsageError("Check the expression, e.g. --jq '.data[].id'", "Invalid --jq expression: %v.", err)
	}
	code, err := gojq.Compile(q)
	if err != nil {
		return app.UsageError("Check the expression, e.g. --jq '.data[].id'", "Invalid --jq expression: %v.", err)
	}
	o.query = code
	return nil
}

func isJSONType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// printResponse prints a successful answer. Nothing reaches stdout unless
// all of it can be printed. After a write, a failure to print says that the
// request succeeded and keeps the answer in the error.
func (o *outputOptions) printResponse(a *app.App, resp *ficapi.Response, noContent string) error {
	out := a.Out
	var buf bytes.Buffer
	a.Out = &buf
	err := o.printAnswer(a, resp, noContent)
	a.Out = out
	if err != nil {
		if o.write {
			return writeSucceeded(err, resp.Body)
		}
		return err
	}
	_, err = out.Write(buf.Bytes())
	return err
}

// writeSucceeded turns a failure met while printing the answer of a write
// into an error that says not to send the request again.
func writeSucceeded(err error, body []byte) error {
	e := app.AsError(err)
	e.Message = strings.TrimSuffix(e.Message, ".") + ". The request succeeded: do not send it again."
	e.Hint = "Its answer is in the error (response, with --json)."
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	body = bytes.TrimSpace(body)
	if json.Valid(body) {
		e.Details["response"] = json.RawMessage(body)
	} else {
		e.Details["response"] = string(body)
	}
	return e
}

func (o *outputOptions) printAnswer(a *app.App, resp *ficapi.Response, noContent string) error {
	if o.headers {
		o.printHeaders(a, resp)
	}
	body := bytes.TrimSpace(resp.Body)
	if len(body) == 0 {
		if resp.Status == http.StatusNoContent {
			if noContent == "" {
				noContent = "No content"
			}
			if !a.JSON && o.jq == "" {
				a.Println(noContent + " (204)")
			}
			return nil
		}
		a.Success("Done (HTTP %d).", resp.Status)
		return nil
	}
	ct := resp.Header.Get("Content-Type")
	// Some answers carry JSON as text/plain (or without a type).
	looseJSON := (ct == "" || strings.HasPrefix(ct, "text/plain")) && json.Valid(body)
	if !isJSONType(ct) && !looseJSON {
		return o.printOther(a, resp, ct)
	}
	return o.printJSONBody(a, body)
}

// printJSONBody prints a JSON document keeping its key order: through --jq,
// as YAML, or indented on a terminal and compact in a pipe.
func (o *outputOptions) printJSONBody(a *app.App, body []byte) error {
	if o.yaml {
		return printYAML(a, body)
	}
	if o.query != nil {
		v, err := decode(body)
		if err != nil {
			return &app.Error{Kind: app.KindAPI, Message: "The API answered with invalid JSON.", Err: err}
		}
		return o.runJQ(a, v)
	}
	var buf bytes.Buffer
	var err error
	if a.OutTTY && !o.minify {
		err = json.Indent(&buf, body, "", "  ")
	} else {
		err = json.Compact(&buf, body)
	}
	if err != nil {
		return &app.Error{Kind: app.KindAPI, Message: "The API answered with invalid JSON.", Err: err}
	}
	buf.WriteByte('\n')
	_, err = a.Out.Write(buf.Bytes())
	return err
}

func (o *outputOptions) printHeaders(a *app.App, resp *ficapi.Response) {
	a.Printf("HTTP %d %s\n", resp.Status, http.StatusText(resp.Status))
	keys := make([]string, 0, len(resp.Header))
	for k := range resp.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range resp.Header[k] {
			a.Printf("%s: %s\n", k, app.Sanitize(v))
		}
	}
	a.Println()
}

func (o *outputOptions) printOther(a *app.App, resp *ficapi.Response, ct string) error {
	if ct == "" {
		ct = "unknown"
	}
	if a.JSON {
		return &app.Error{Kind: app.KindAPI, Status: resp.Status, Message: fmt.Sprintf("The answer is not JSON (content-type: %s, %d bytes).", ct, len(resp.Body)), Hint: "Run again without --json to see it (add --output-html for HTML)."}
	}
	a.Info("Response is not JSON (content-type: %s, status: %d, content-length: %d)", ct, resp.Status, len(resp.Body))
	if o.query != nil {
		return app.Errorf(app.KindAPI, "Drop --jq for this operation.", "--jq needs a JSON answer, this one is %s.", ct)
	}
	if strings.Contains(ct, "text/html") && !o.outputHTML {
		if o.write {
			a.Hint("The request succeeded: do not send it again. Add --output-html next time to print such answers.")
			return nil
		}
		a.Hint("Add --output-html to print it.")
		return nil
	}
	body := resp.Body
	if a.OutTTY {
		body = []byte(app.Sanitize(string(body)))
	}
	if _, err := a.Out.Write(body); err != nil {
		return err
	}
	if !bytes.HasSuffix(body, []byte("\n")) {
		a.Println()
	}
	return nil
}

// runJQ prints the results of --jq on v, only once the whole filter has
// succeeded. Strings are printed raw, one per line, as gh does; with --json
// every result is printed as JSON.
func (o *outputOptions) runJQ(a *app.App, v any) error {
	var buf bytes.Buffer
	iter := o.query.Run(v)
	for {
		r, ok := iter.Next()
		if !ok {
			break
		}
		if err, ok := r.(error); ok {
			if he, ok := err.(*gojq.HaltError); ok && he.Value() == nil {
				break
			}
			return app.Errorf(app.KindFailed, "The request itself succeeded. Check the expression against the answer (run without --jq to see it).", "--jq failed: %v.", err)
		}
		if s, ok := r.(string); ok && !a.JSON {
			if a.OutTTY {
				s = app.Sanitize(s)
			}
			buf.WriteString(s + "\n")
			continue
		}
		if err := o.writeJSON(&buf, a, r); err != nil {
			return err
		}
	}
	_, err := a.Out.Write(buf.Bytes())
	return err
}

func (o *outputOptions) writeJSON(w io.Writer, a *app.App, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if a.OutTTY && !o.minify {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

// printYAML converts JSON to YAML keeping the key order.
func printYAML(a *app.App, data []byte) error {
	var n yaml.Node
	if err := yaml.Unmarshal(data, &n); err != nil {
		return &app.Error{Kind: app.KindAPI, Message: "The API answered with invalid JSON.", Err: err}
	}
	resetStyle(&n)
	enc := yaml.NewEncoder(a.Out)
	enc.SetIndent(2)
	if err := enc.Encode(&n); err != nil {
		return err
	}
	return enc.Close()
}

func resetStyle(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		n.Style = 0
	} else if n.Kind != yaml.ScalarNode {
		n.Style = 0
	}
	for _, c := range n.Content {
		resetStyle(c)
	}
}

// decode parses JSON into values gojq understands (numbers as int or
// float64).
func decode(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data after JSON")
	}
	return normalize(v), nil
}

func normalize(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i)
		}
		f, _ := t.Float64()
		return f
	case []any:
		for i := range t {
			t[i] = normalize(t[i])
		}
	case map[string]any:
		for k := range t {
			t[k] = normalize(t[k])
		}
	}
	return v
}
