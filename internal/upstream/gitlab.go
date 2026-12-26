package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Wolfx56/lum/internal/config"
	"github.com/Wolfx56/lum/internal/semver"
	"github.com/Wolfx56/lum/internal/version"
)

// DefaultGitLabURL is the public GitLab instance (API under /api/v4).
const DefaultGitLabURL = config.DefaultGitLabURL

// GitLabOptions configures the GitLab client.
type GitLabOptions struct {
	Token    config.Secret // optional for public projects, required for private ones
	CacheTTL time.Duration // responses younger than this are served without any request
	BaseURL  string        // defaults to DefaultGitLabURL (tests use httptest)
	Client   *http.Client  // defaults to a client with a 15s timeout
	Now      func() time.Time
}

// GitLab resolves releases through the GitLab REST API v4, with an ETag cache:
// within CacheTTL a cached response is reused as is; afterwards the request is
// conditional (If-None-Match), and a 304 does not consume quota.
type GitLab struct {
	opts GitLabOptions

	mu    sync.Mutex
	cache map[string]*cacheEntry
}

// NewGitLab returns a GitLab client.
func NewGitLab(opts GitLabOptions) *GitLab {
	if opts.BaseURL == "" {
		opts.BaseURL = DefaultGitLabURL
	}
	opts.BaseURL = strings.TrimRight(opts.BaseURL, "/")
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: 15 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &GitLab{opts: opts, cache: map[string]*cacheEntry{}}
}

// GitLab releases have no draft/prerelease flags. An upcoming release is
// skipped (like a GitHub draft); a prerelease is recognised from the SemVer
// suffix of the tag (e.g. 2.0.0-beta.1), the same way the tag fallback does.
type glRelease struct {
	TagName         string    `json:"tag_name"`
	Name            string    `json:"name"`
	Description     string    `json:"description"`
	ReleasedAt      time.Time `json:"released_at"`
	UpcomingRelease bool      `json:"upcoming_release"`
}

type glTag struct {
	Name string `json:"name"`
}

// Latest returns the latest release of u.Repo:
//   - releases are listed newest first; upcoming releases are skipped;
//   - include_prerelease false: the first matching release whose tag is not a
//     prerelease; true: the first matching release, prereleases included;
//   - no release at all: the highest matching version among /repository/tags.
func (g *GitLab) Latest(ctx context.Context, u config.Upstream) (Release, error) {
	if u.Type != config.UpstreamGitLab {
		return Release{}, fmt.Errorf("unsupported upstream type %q", u.Type)
	}
	re, err := regexp.Compile(u.TagRegex)
	if err != nil {
		return Release{}, fmt.Errorf("tag_regex: %w", err)
	}
	project := "/api/v4/projects/" + url.PathEscape(u.Repo)

	var rels []glRelease
	found, err := g.getJSON(ctx, project+"/releases?per_page=30", &rels)
	if err != nil {
		return Release{}, err
	}
	if !found {
		return Release{}, fmt.Errorf("%w: %s", ErrNotFound, u.Repo)
	}
	for _, rel := range rels {
		if rel.UpcomingRelease {
			continue
		}
		raw, ok := normalize(re, rel.TagName)
		if !ok {
			continue
		}
		pre := false
		if v, err := semver.Parse(raw); err == nil {
			pre = v.IsPrerelease()
		}
		if pre && !u.IncludePrerelease {
			continue
		}
		return g.fromRelease(u, rel, raw, pre), nil
	}
	if len(rels) > 0 {
		return Release{}, fmt.Errorf("%w: none of the %d latest releases", ErrNoMatchingVersion, len(rels))
	}
	return g.latestTag(ctx, u, re, project)
}

// latestTag is the fallback for projects that publish tags but no releases.
func (g *GitLab) latestTag(ctx context.Context, u config.Upstream, re *regexp.Regexp, project string) (Release, error) {
	var tags []glTag
	found, err := g.getJSON(ctx, project+"/repository/tags?per_page=100", &tags)
	if err != nil {
		return Release{}, err
	}
	if !found {
		return Release{}, fmt.Errorf("%w: %s", ErrNotFound, u.Repo)
	}
	var best *semver.Version
	var bestTag string
	for _, t := range tags {
		raw, ok := normalize(re, t.Name)
		if !ok {
			continue
		}
		v, err := semver.Parse(raw)
		if err != nil || (v.IsPrerelease() && !u.IncludePrerelease) {
			continue
		}
		if best == nil || semver.Compare(v, *best) > 0 {
			best, bestTag = &v, t.Name
		}
	}
	if best == nil {
		return Release{}, fmt.Errorf("%w: no release and none of the %d tags", ErrNoMatchingVersion, len(tags))
	}
	return Release{
		Version:    best.String(),
		Tag:        bestTag,
		URL:        g.opts.BaseURL + "/" + u.Repo + "/-/tags/" + url.PathEscape(bestTag),
		Prerelease: best.IsPrerelease(),
	}, nil
}

func (g *GitLab) fromRelease(u config.Upstream, r glRelease, v string, prerelease bool) Release {
	return Release{
		Version:     v,
		Tag:         r.TagName,
		Name:        r.Name,
		URL:         g.opts.BaseURL + "/" + u.Repo + "/-/releases/" + url.PathEscape(r.TagName),
		Body:        r.Description,
		PublishedAt: r.ReleasedAt,
		Prerelease:  prerelease,
	}
}

// getJSON decodes the response of path into out. found is false on a 404.
func (g *GitLab) getJSON(ctx context.Context, path string, out any) (found bool, err error) {
	status, body, err := g.get(ctx, path)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return false, fmt.Errorf("gitlab %s: invalid JSON: %w", path, err)
	}
	return true, nil
}

// get performs a cached, conditional GET. It returns 200 or 404, anything else is an error.
func (g *GitLab) get(ctx context.Context, path string) (int, []byte, error) {
	now := g.opts.Now()
	g.mu.Lock()
	entry := g.cache[path]
	g.mu.Unlock()
	if entry != nil && now.Sub(entry.fetched) < g.opts.CacheTTL {
		return entry.status, entry.body, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.opts.BaseURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "lum/"+version.Version)
	if g.opts.Token.IsSet() {
		req.Header.Set("PRIVATE-TOKEN", g.opts.Token.Reveal())
	}
	if entry != nil && entry.etag != "" {
		req.Header.Set("If-None-Match", entry.etag)
	}

	resp, err := g.opts.Client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("gitlab %s: %w", path, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		if entry == nil {
			return 0, nil, fmt.Errorf("gitlab %s: 304 without a cached response", path)
		}
		g.store(path, &cacheEntry{status: entry.status, etag: entry.etag, body: entry.body, fetched: now})
		return entry.status, entry.body, nil
	case http.StatusOK, http.StatusNotFound:
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		if err != nil {
			return 0, nil, fmt.Errorf("gitlab %s: reading response: %w", path, err)
		}
		g.store(path, &cacheEntry{status: resp.StatusCode, etag: resp.Header.Get("ETag"), body: body, fetched: now})
		return resp.StatusCode, body, nil
	case http.StatusUnauthorized:
		return 0, nil, fmt.Errorf("gitlab %s: authentication failed (401), check gitlab.token", path)
	case http.StatusTooManyRequests:
		return 0, nil, fmt.Errorf("gitlab %s: rate limit exceeded", path)
	case http.StatusForbidden:
		return 0, nil, fmt.Errorf("gitlab %s: access denied (403)", path)
	default:
		return 0, nil, fmt.Errorf("gitlab %s: unexpected status %d", path, resp.StatusCode)
	}
}

func (g *GitLab) store(path string, e *cacheEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cache[path] = e
}
