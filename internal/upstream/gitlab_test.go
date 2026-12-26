package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wolfx56/lum/internal/config"
)

func newGitLabClient(t *testing.T, f *fakeGitHub, opts GitLabOptions) *GitLab {
	t.Helper()
	f.t = t
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	opts.BaseURL = srv.URL
	return NewGitLab(opts)
}

func gl(repo string) config.Upstream {
	return config.Upstream{Type: config.UpstreamGitLab, Repo: repo, TagRegex: config.DefaultTagRegex}
}

const glBackReleases = `[
	{"tag_name":"1.10.3","name":"1.10.3","description":"## Changes\n- release","released_at":"2026-11-05T19:22:45.700Z","upcoming_release":false},
	{"tag_name":"1.10.0","name":"1.10.0","released_at":"2026-07-15T06:45:55.453Z"}
]`

func TestLatestGitLabRelease(t *testing.T) {
	f := &fakeGitHub{routes: map[string]string{
		"/api/v4/projects/wolfx.ovh%2Fortho-companion-back/releases?per_page=30": glBackReleases,
	}}
	c := newGitLabClient(t, f, GitLabOptions{Token: "glpat-test"})

	rel, err := c.Latest(context.Background(), gl("wolfx.ovh/ortho-companion-back"))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "1.10.3" || rel.Tag != "1.10.3" || !strings.Contains(rel.Body, "release") || rel.PublishedAt.IsZero() {
		t.Errorf("unexpected release: %+v", rel)
	}
	if !strings.HasSuffix(rel.URL, "/wolfx.ovh/ortho-companion-back/-/releases/1.10.3") {
		t.Errorf("unexpected release URL: %q", rel.URL)
	}
	if got := f.requests[0].Header.Get("PRIVATE-TOKEN"); got != "glpat-test" {
		t.Errorf("PRIVATE-TOKEN = %q, want glpat-test", got)
	}
	if got := f.requests[0].Header.Get("User-Agent"); !strings.HasPrefix(got, "lum/") {
		t.Errorf("User-Agent = %q", got)
	}
}

func TestGitLabSkipsPrereleaseAndUpcoming(t *testing.T) {
	f := &fakeGitHub{routes: map[string]string{
		"/api/v4/projects/a%2Fb/releases?per_page=30": `[
			{"tag_name":"v2.0.0-beta.2","upcoming_release":true},
			{"tag_name":"v2.0.0-beta.1"},
			{"tag_name":"nightly-2026-10-17"},
			{"tag_name":"v1.9.0","name":"1.9.0"}
		]`,
	}}
	c := newGitLabClient(t, f, GitLabOptions{})
	u := gl("a/b")
	u.TagRegex = `^v(?P<version>\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?)$`

	rel, err := c.Latest(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "1.9.0" || rel.Tag != "v1.9.0" || rel.Prerelease {
		t.Errorf("want the latest stable matching release, got %+v", rel)
	}

	u.IncludePrerelease = true
	rel, err = c.Latest(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "2.0.0-beta.1" || !rel.Prerelease {
		t.Errorf("want the most recent non-upcoming matching release, got %+v", rel)
	}
}

func TestGitLabFallbackToTags(t *testing.T) {
	f := &fakeGitHub{routes: map[string]string{
		"/api/v4/projects/a%2Fsub%2Fb/releases?per_page=30":         `[]`,
		"/api/v4/projects/a%2Fsub%2Fb/repository/tags?per_page=100": `[{"name":"v1.9.0"},{"name":"v1.10.0"},{"name":"v2.0.0-rc.1"},{"name":"latest"},{"name":"v1.2.0"}]`,
	}}
	c := newGitLabClient(t, f, GitLabOptions{})
	u := gl("a/sub/b")
	u.TagRegex = `^v(?P<version>\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?)$`

	rel, err := c.Latest(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	// Highest version, numeric comparison, prereleases excluded.
	if rel.Version != "1.10.0" || rel.Tag != "v1.10.0" || !strings.HasSuffix(rel.URL, "/a/sub/b/-/tags/v1.10.0") {
		t.Errorf("unexpected tag release: %+v", rel)
	}
	if f.count() != 2 {
		t.Errorf("want /releases then /repository/tags, got %d requests", f.count())
	}
}

func TestGitLabCacheTTLAndETag(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	f := &fakeGitHub{etag: `"gl"`, routes: map[string]string{
		"/api/v4/projects/wolfx.ovh%2Fortho-companion-back/releases?per_page=30": glBackReleases,
	}}
	c := newGitLabClient(t, f, GitLabOptions{CacheTTL: 15 * time.Minute, Now: func() time.Time { return now }})
	ctx := context.Background()
	u := gl("wolfx.ovh/ortho-companion-back")

	if _, err := c.Latest(ctx, u); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	if _, err := c.Latest(ctx, u); err != nil {
		t.Fatal(err)
	}
	if f.count() != 1 {
		t.Fatalf("requests within TTL = %d, want 1", f.count())
	}
	now = now.Add(10 * time.Minute)
	rel, err := c.Latest(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if f.count() != 2 || f.requests[1].Header.Get("If-None-Match") != `"gl"` {
		t.Fatalf("expected a conditional request, got %d requests", f.count())
	}
	if rel.Version != "1.10.3" {
		t.Errorf("304 must reuse the cached release, got %+v", rel)
	}
}

func TestGitLabErrors(t *testing.T) {
	cases := []struct {
		name   string
		fake   *fakeGitHub
		want   error
		substr string
	}{
		{"project not found", &fakeGitHub{routes: map[string]string{}}, ErrNotFound, "a/b"},
		{"no matching release", &fakeGitHub{routes: map[string]string{
			"/api/v4/projects/a%2Fb/releases?per_page=30": `[{"tag_name":"release-candidate"}]`,
		}}, ErrNoMatchingVersion, "1 latest releases"},
		{"no matching tag", &fakeGitHub{routes: map[string]string{
			"/api/v4/projects/a%2Fb/releases?per_page=30":         `[]`,
			"/api/v4/projects/a%2Fb/repository/tags?per_page=100": `[{"name":"latest"}]`,
		}}, ErrNoMatchingVersion, "1 tags"},
		{"unauthorized", &fakeGitHub{status: http.StatusUnauthorized}, nil, "check gitlab.token"},
		{"forbidden", &fakeGitHub{status: http.StatusForbidden}, nil, "access denied (403)"},
		{"rate limited", &fakeGitHub{status: http.StatusTooManyRequests}, nil, "rate limit exceeded"},
		{"server error", &fakeGitHub{status: http.StatusBadGateway}, nil, "unexpected status 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newGitLabClient(t, tc.fake, GitLabOptions{})
			_, err := c.Latest(context.Background(), gl("a/b"))
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("error %v is not %v", err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.substr) {
				t.Errorf("error %q does not contain %q", err, tc.substr)
			}
		})
	}
}

func TestGitLabURLWithBasePath(t *testing.T) {
	f := &fakeGitHub{routes: map[string]string{
		"/gitlab/api/v4/projects/a%2Fb/releases?per_page=30": glBackReleases,
	}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := NewGitLab(GitLabOptions{BaseURL: srv.URL + "/gitlab/"})

	rel, err := c.Latest(context.Background(), gl("a/b"))
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/gitlab/a/b/-/releases/1.10.3"; rel.URL != want {
		t.Errorf("release URL = %q, want %q", rel.URL, want)
	}
}

func TestGitLabRejectsOtherType(t *testing.T) {
	c := NewGitLab(GitLabOptions{})
	if _, err := c.Latest(context.Background(), gh("a/b")); err == nil || !strings.Contains(err.Error(), "unsupported upstream type") {
		t.Fatalf("want an unsupported type error, got %v", err)
	}
}
