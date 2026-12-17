// Command gen turns the OpenAPI YAML into the compact JSON embedded by
// package openapi. Run it with `go generate ./internal/openapi` (or
// bin/update-spec.sh, which runs it after downloading a new spec).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/16bitsrl/fattureincloud-cli/internal/openapi"
)

func main() {
	specPath := flag.String("spec", "resources/openapi/fattureincloud.yaml", "OpenAPI YAML")
	outPath := flag.String("out", "internal/openapi/spec.json", "output JSON")
	flag.Parse()
	src, err := os.ReadFile(*specPath)
	if err != nil {
		fail(err)
	}
	out, err := Generate(src)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(*outPath, out, 0o644); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "wrote %s (%d bytes)\n", *outPath, len(out))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "gen:", err)
	os.Exit(1)
}

var httpMethods = []string{"get", "put", "post", "delete", "patch", "head", "options"}

// reservedFlags are the flags every `fic api` operation command has; a
// parameter must not take one of these names.
var reservedFlags = []string{
	"field", "input", "json", "yaml", "minify", "headers", "output-html", "jq",
	"all", "limit", "yes", "dry-run", "help", "quiet", "no-input", "verbose", "color", "no-color",
}

// Generate converts the YAML spec into the embedded JSON.
func Generate(src []byte) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(src, &root); err != nil {
		return nil, err
	}
	if len(root.Content) == 0 {
		return nil, fmt.Errorf("empty spec")
	}
	doc := root.Content[0]
	var whole map[string]any
	if err := doc.Decode(&whole); err != nil {
		return nil, err
	}
	g := &generator{doc: whole}

	spec := openapi.Spec{}
	if info, ok := whole["info"].(map[string]any); ok {
		spec.Version = str(info["version"])
	}
	paths := mapping(doc, "paths")
	if paths == nil {
		return nil, fmt.Errorf("no paths")
	}
	seen := map[string]string{}
	for i := 0; i+1 < len(paths.Content); i += 2 {
		path := paths.Content[i].Value
		var item map[string]any
		if err := paths.Content[i+1].Decode(&item); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		pathParams, _ := item["parameters"].([]any)
		// Methods in the order they appear in the file.
		node := paths.Content[i+1]
		for j := 0; j+1 < len(node.Content); j += 2 {
			method := node.Content[j].Value
			if !contains(httpMethods, method) {
				continue
			}
			raw, _ := item[method].(map[string]any)
			op, err := g.operation(path, method, raw, pathParams)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(method), path, err)
			}
			if prev, dup := seen[op.Command]; dup {
				return nil, fmt.Errorf("command %q used by %s and %s %s", op.Command, prev, op.Method, op.Path)
			}
			seen[op.Command] = op.Method + " " + op.Path
			spec.Operations = append(spec.Operations, op)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(spec); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type generator struct {
	doc map[string]any
}

func (g *generator) operation(path, method string, raw map[string]any, pathParams []any) (*openapi.Operation, error) {
	id := str(raw["operationId"])
	if id == "" {
		return nil, fmt.Errorf("missing operationId")
	}
	op := &openapi.Operation{
		ID:          id,
		Command:     CommandName(id),
		Method:      strings.ToUpper(method),
		Path:        path,
		Summary:     oneLine(str(raw["summary"])),
		Description: strings.TrimSpace(str(raw["description"])),
	}
	for _, t := range list(raw["tags"]) {
		op.Tags = append(op.Tags, str(t))
	}

	// Path-level parameters, overridden by operation-level ones.
	var params []map[string]any
	add := func(items []any) error {
		for _, it := range items {
			p, err := g.resolve(it)
			if err != nil {
				return err
			}
			for k, q := range params {
				if q["name"] == p["name"] && q["in"] == p["in"] {
					params = append(params[:k], params[k+1:]...)
					break
				}
			}
			params = append(params, p)
		}
		return nil
	}
	if err := add(pathParams); err != nil {
		return nil, err
	}
	opParams, _ := raw["parameters"].([]any)
	if err := add(opParams); err != nil {
		return nil, err
	}
	flags := map[string]bool{}
	for _, p := range params {
		in := str(p["in"])
		if in != "path" && in != "query" {
			continue
		}
		name := str(p["name"])
		param := &openapi.Param{
			Name:        name,
			In:          in,
			Flag:        OptionName(name),
			Required:    p["required"] == true || in == "path",
			Description: oneLine(str(p["description"])),
		}
		if schema, ok := p["schema"].(map[string]any); ok {
			param.Type = str(schema["type"])
			for _, e := range list(schema["enum"]) {
				param.Enum = append(param.Enum, scalar(e))
			}
			if d, ok := schema["default"]; ok && d != nil {
				param.Default = scalar(d)
			}
			if ex, ok := schema["example"]; ok && ex != nil {
				param.Example = scalar(ex)
			}
		}
		if param.Flag == "" || contains(reservedFlags, param.Flag) || flags[param.Flag] {
			return nil, fmt.Errorf("parameter %q cannot become option --%s", name, param.Flag)
		}
		flags[param.Flag] = true
		op.Params = append(op.Params, param)
	}

	if rb, ok := raw["requestBody"]; ok {
		body, err := g.resolve(rb)
		if err != nil {
			return nil, err
		}
		b := &openapi.Body{Required: body["required"] == true}
		b.ContentTypes = sortedKeys(body["content"])
		op.Body = b
	}

	if responses, ok := raw["responses"].(map[string]any); ok {
		var types []string
		for code, r := range responses {
			if !strings.HasPrefix(code, "2") {
				continue
			}
			resp, err := g.resolve(r)
			if err != nil {
				return nil, err
			}
			if code == "204" {
				op.NoContent = oneLine(str(resp["description"]))
				if op.NoContent == "" {
					op.NoContent = "No content"
				}
			}
			for _, ct := range sortedKeys(resp["content"]) {
				if !contains(types, ct) {
					types = append(types, ct)
				}
			}
		}
		sort.Strings(types)
		op.ResponseTypes = types
	}

	for _, req := range list(raw["security"]) {
		m, _ := req.(map[string]any)
		for _, s := range list(m["OAuth2AuthenticationCodeFlow"]) {
			if !contains(op.Scopes, str(s)) {
				op.Scopes = append(op.Scopes, str(s))
			}
		}
	}
	return op, nil
}

// resolve follows a local $ref ("#/components/parameters/x").
func (g *generator) resolve(v any) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected %T", v)
	}
	for depth := 0; depth < 10; depth++ {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m, nil
		}
		if !strings.HasPrefix(ref, "#/") {
			return nil, fmt.Errorf("external $ref %q", ref)
		}
		var cur any = g.doc
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			cm, ok := cur.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("bad $ref %q", ref)
			}
			cur = cm[part]
		}
		if m, ok = cur.(map[string]any); !ok {
			return nil, fmt.Errorf("unresolved $ref %q", ref)
		}
	}
	return nil, fmt.Errorf("$ref loop")
}

var (
	lowerUpper = regexp.MustCompile(`([a-z])([A-Z])`)
	upperRun   = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
	brackets   = regexp.MustCompile(`\[([^\]]*)\]`)
	invalid    = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
	dashes     = regexp.MustCompile(`-+`)
)

// CommandName turns an operationId into the command name, like fic 1.x:
// listIssuedDocuments -> list-issued-documents, sendEInvoice ->
// send-e-invoice, uploadF24Attachment -> upload-f24attachment.
func CommandName(operationID string) string {
	return kebab(operationID)
}

// OptionName turns a parameter name into its option: company_id ->
// company-id, fieldset[clients] -> fieldset-clients.
func OptionName(param string) string {
	s := brackets.ReplaceAllString(param, "-$1")
	s = invalid.ReplaceAllString(s, "")
	return kebab(s)
}

func kebab(s string) string {
	s = lowerUpper.ReplaceAllString(s, "$1-$2")
	s = upperRun.ReplaceAllString(s, "$1-$2")
	s = strings.ToLower(strings.ReplaceAll(s, "_", "-"))
	s = dashes.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// --- small helpers ------------------------------------------------------------

func mapping(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func scalar(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func sortedKeys(v any) []string {
	m, _ := v.(map[string]any)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
