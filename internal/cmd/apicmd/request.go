package apicmd

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/ficapi"
)

// requestBody is what --input or --field produced.
type requestBody struct {
	json []byte // JSON body
	// multipart form: values and files (field -> local path), in order.
	form  [][2]string
	files [][2]string
	// multipart payload, built from form and files.
	data        []byte
	contentType string
}

func (b *requestBody) empty() bool { return b.json == nil && b.data == nil }

func (b *requestBody) apply(req *ficapi.Request) {
	switch {
	case b.json != nil:
		req.Body = b.json
		req.ContentType = "application/json"
	case b.data != nil:
		req.Body = b.data
		req.ContentType = b.contentType
	}
}

// documentType returns data.type of a JSON body (issued document type),
// used to pick the scope.
func (b *requestBody) documentType() string {
	if b.json == nil {
		return ""
	}
	var v struct {
		Data struct {
			Type any `json:"type"`
		} `json:"data"`
	}
	if json.Unmarshal(b.json, &v) != nil {
		return ""
	}
	s, _ := v.Data.Type.(string)
	return s
}

// describe returns the body for --dry-run.
func (b *requestBody) describe() any {
	switch {
	case b.json != nil:
		return json.RawMessage(b.json)
	case b.data != nil:
		form := map[string]string{}
		for _, kv := range b.form {
			form[kv[0]] = kv[1]
		}
		files := map[string]string{}
		for _, kv := range b.files {
			files[kv[0]] = kv[1]
		}
		return map[string]any{"content_type": "multipart/form-data", "fields": form, "files": files}
	}
	return nil
}

// readInput reads --input: inline JSON, @file or @- (stdin).
func readInput(a *app.App, input string) ([]byte, error) {
	switch {
	case input == "@-":
		data, err := io.ReadAll(a.In)
		if err != nil {
			return nil, app.UsageError("", "Cannot read the body from stdin: %v", err)
		}
		return data, nil
	case strings.HasPrefix(input, "@"):
		data, err := os.ReadFile(input[1:])
		if err != nil {
			return nil, app.UsageError("Check the path after @.", "Cannot read %s: %v", input[1:], pathError(err))
		}
		return data, nil
	}
	return []byte(input), nil
}

func pathError(err error) error {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err
	}
	return err
}

// buildBody turns --input or --field into a body. Fields with an @path
// value (or every field, when the operation only accepts multipart) are
// sent as multipart/form-data; otherwise as a JSON object, where
// data[name]=x nests.
func buildBody(a *app.App, input string, fields []string, multipartOnly bool) (*requestBody, error) {
	b := &requestBody{}
	if input != "" && len(fields) > 0 {
		return nil, app.UsageError("Put every field in the --input JSON, or use only --field.", "--input cannot be combined with --field.")
	}
	if input != "" {
		data, err := readInput(a, input)
		if err != nil {
			return nil, err
		}
		data = bytes.TrimSpace(data)
		if !json.Valid(data) {
			var v any
			err := json.Unmarshal(data, &v)
			return nil, app.UsageError(`Pass a JSON object, e.g. --input '{"data": {"name": "Rossi"}}', or --input @file.json`, "The --input body is not valid JSON: %v.", err)
		}
		b.json = data
		return b, nil
	}
	if len(fields) == 0 {
		return b, nil
	}
	hasFile := false
	pairs := make([][2]string, 0, len(fields))
	for _, f := range fields {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k == "" {
			return nil, app.UsageError("Use --field key=value, e.g. --field data[name]=Rossi", "Invalid --field %q: expected key=value.", f)
		}
		if strings.HasPrefix(v, "@") && len(v) > 1 {
			hasFile = true
		}
		pairs = append(pairs, [2]string{k, v})
	}
	if hasFile || multipartOnly {
		buf := &bytes.Buffer{}
		mw := multipart.NewWriter(buf)
		for _, kv := range pairs {
			k, v := kv[0], kv[1]
			if strings.HasPrefix(v, "@") && len(v) > 1 {
				path := v[1:]
				data, err := os.ReadFile(path)
				if err != nil {
					return nil, app.UsageError("Check the path after @.", "Cannot read %s: %v", path, pathError(err))
				}
				part, err := mw.CreateFormFile(k, filepath.Base(path))
				if err != nil {
					return nil, err
				}
				part.Write(data)
				b.files = append(b.files, [2]string{k, path})
				continue
			}
			_ = mw.WriteField(k, v)
			b.form = append(b.form, kv)
		}
		if err := mw.Close(); err != nil {
			return nil, err
		}
		b.data = buf.Bytes()
		b.contentType = mw.FormDataContentType()
		return b, nil
	}
	obj := map[string]any{}
	for _, kv := range pairs {
		if err := setNested(obj, kv[0], kv[1]); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	b.json = data
	return b, nil
}

// setNested sets key (a, or a[b][c]) in obj.
func setNested(obj map[string]any, key, value string) error {
	name, rest, nested := strings.Cut(key, "[")
	if !nested {
		obj[key] = value
		return nil
	}
	if name == "" || rest == "" {
		return app.UsageError("Use --field data[name]=value", "Invalid --field key %q.", key)
	}
	path := []string{name}
	for rest != "" {
		part, after, ok := strings.Cut(rest, "]")
		if !ok || part == "" {
			return app.UsageError("Use --field data[name]=value", "Invalid --field key %q.", key)
		}
		path = append(path, part)
		rest = strings.TrimPrefix(after, "[")
		if after != "" && !strings.HasPrefix(after, "[") {
			return app.UsageError("Use --field data[name]=value", "Invalid --field key %q.", key)
		}
	}
	cur := obj
	for _, p := range path[:len(path)-1] {
		next, ok := cur[p].(map[string]any)
		if !ok {
			if _, taken := cur[p]; taken {
				return app.UsageError("", "--field %q conflicts with another --field.", key)
			}
			next = map[string]any{}
			cur[p] = next
		}
		cur = next
	}
	cur[path[len(path)-1]] = value
	return nil
}

// printDryRun prints the request that would be sent.
func printDryRun(a *app.App, req *ficapi.Request, body *requestBody) error {
	u := a.APIBase() + req.Path
	if len(req.Query) > 0 {
		u += "?" + req.Query.Encode()
	}
	out := map[string]any{"method": req.Method, "url": u}
	if !body.empty() {
		out["body"] = body.describe()
	}
	if err := a.PrintJSON(out); err != nil {
		return err
	}
	a.Hint("Nothing was sent. Scopes were checked only if the sign-in knows them; the API validates the body.")
	return nil
}
