package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Default endpoints. FIC_RELEASES_API and FIC_DOWNLOAD_BASE point them at a
// fake release server in tests; they never turn verification off.
const (
	DefaultAPI          = "https://api.github.com/repos/" + Repo
	DefaultDownloadBase = "https://github.com/" + Repo + "/releases"
)

// MaxArchiveSize limits any download.
const MaxArchiveSize = 200 << 20

// ErrRateLimited is returned when GitHub answers 403 or 429.
var ErrRateLimited = errors.New("GitHub refused the request (rate limit); try again later")

// ErrNotFound is returned when a release or one of its files does not exist.
var ErrNotFound = errors.New("not found")

// Source talks to the release server.
type Source struct {
	HTTP         *http.Client
	API          string // https://api.github.com/repos/<owner>/<repo>
	DownloadBase string // https://github.com/<owner>/<repo>/releases
	UserAgent    string
}

// NewSource builds a Source from the environment.
func NewSource(client *http.Client, getenv func(string) string, userAgent string) *Source {
	s := &Source{HTTP: client, API: DefaultAPI, DownloadBase: DefaultDownloadBase, UserAgent: userAgent}
	if getenv != nil {
		if v := getenv("FIC_RELEASES_API"); v != "" {
			s.API = strings.TrimRight(v, "/")
		}
		if v := getenv("FIC_DOWNLOAD_BASE"); v != "" {
			s.DownloadBase = strings.TrimRight(v, "/")
		}
	}
	return s
}

type ghRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

// Latest returns the newest published release (no drafts, no prereleases)
// that has asset and checksums.txt.
func (s *Source) Latest(ctx context.Context, asset string) (string, error) {
	body, err := s.get(ctx, s.API+"/releases?per_page=30", 4<<20)
	if err != nil {
		return "", err
	}
	var list []ghRelease
	if err := json.Unmarshal(body, &list); err != nil {
		return "", fmt.Errorf("unexpected answer from the release server: %w", err)
	}
	var best Version
	found := ""
	for _, r := range list {
		if r.Draft || r.Prerelease {
			continue
		}
		v, ok := ParseVersion(r.TagName)
		if !ok || v.Pre != "" {
			continue
		}
		var hasAsset, hasSums bool
		for _, a := range r.Assets {
			hasAsset = hasAsset || a.Name == asset
			hasSums = hasSums || a.Name == ChecksumsFile
		}
		if !hasAsset || !hasSums {
			continue
		}
		if found == "" || v.Compare(best) > 0 {
			best, found = v, v.String()
		}
	}
	if found == "" {
		return "", fmt.Errorf("no release with %s was found: %w", asset, ErrNotFound)
	}
	return found, nil
}

// Download fetches a file of release version (without "v").
func (s *Source) Download(ctx context.Context, version, file string) ([]byte, error) {
	return s.get(ctx, s.DownloadBase+"/download/v"+version+"/"+file, MaxArchiveSize)
}

// ReleaseURL is the page of a release, for messages.
func ReleaseURL(version string) string {
	return "https://github.com/" + Repo + "/releases/tag/v" + version
}

func (s *Source) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", s.UserAgent)
	if strings.HasPrefix(url, s.API) {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, ErrRateLimited
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%s: %w", url, ErrNotFound)
	case resp.StatusCode/100 != 2:
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("%s is too large (%d bytes)", url, resp.ContentLength)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is too large", url)
	}
	return data, nil
}
