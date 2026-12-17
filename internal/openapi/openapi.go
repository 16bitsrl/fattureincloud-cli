// Package openapi holds a compact description of the Fatture in Cloud API
// operations, generated from resources/openapi/fattureincloud.yaml. The
// 2 MB YAML is never read at runtime: `go generate` turns it into spec.json,
// embedded here and decoded only when an `fic api` command needs it.
package openapi

//go:generate go run ./gen -spec ../../resources/openapi/fattureincloud.yaml -out spec.json

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

// Spec lists every operation.
type Spec struct {
	// Version of the API description (info.version).
	Version    string       `json:"version"`
	Operations []*Operation `json:"operations"`
}

// Operation is one API call, exposed as `fic api <Command>`.
type Operation struct {
	ID          string   `json:"id"`
	Command     string   `json:"command"`
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Summary     string   `json:"summary,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Params      []*Param `json:"params,omitempty"`
	Body        *Body    `json:"body,omitempty"`
	// ResponseTypes are the content types of the successful answers.
	ResponseTypes []string `json:"response_types,omitempty"`
	// NoContent is the description of a 204 answer, when there is one.
	NoContent string `json:"no_content,omitempty"`
	// Scopes of the OAuth2AuthenticationCodeFlow requirement (any one is
	// enough).
	Scopes []string `json:"scopes,omitempty"`
}

// Param is a path or query parameter, exposed as --Flag.
type Param struct {
	Name        string   `json:"name"`
	In          string   `json:"in"`
	Flag        string   `json:"flag"`
	Required    bool     `json:"required,omitempty"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Default     string   `json:"default,omitempty"`
	Example     string   `json:"example,omitempty"`
}

// Body describes the request body.
type Body struct {
	ContentTypes []string `json:"content_types"`
	Required     bool     `json:"required,omitempty"`
}

//go:embed spec.json
var specJSON []byte

var (
	loadOnce sync.Once
	loaded   *Spec
	loadErr  error
)

// Load decodes the embedded description once.
func Load() (*Spec, error) {
	loadOnce.Do(func() {
		var s Spec
		if err := json.Unmarshal(specJSON, &s); err != nil {
			loadErr = fmt.Errorf("embedded API description: %w", err)
			return
		}
		loaded = &s
	})
	return loaded, loadErr
}

// Raw returns the embedded JSON (for the freshness test).
func Raw() []byte { return specJSON }

// Find returns the operation with the given command name.
func (s *Spec) Find(command string) *Operation {
	for _, op := range s.Operations {
		if op.Command == command {
			return op
		}
	}
	return nil
}

// Param returns the parameter with the given location and name.
func (op *Operation) Param(in, name string) *Param {
	for _, p := range op.Params {
		if p.In == in && p.Name == name {
			return p
		}
	}
	return nil
}

// HasJSONBody reports whether the body accepts application/json.
func (op *Operation) HasJSONBody() bool {
	if op.Body == nil {
		return false
	}
	for _, ct := range op.Body.ContentTypes {
		if ct == "application/json" {
			return true
		}
	}
	return false
}

// Paginated reports whether the operation has a `page` query parameter.
func (op *Operation) Paginated() bool { return op.Param("query", "page") != nil }
