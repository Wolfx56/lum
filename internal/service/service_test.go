package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wolfx56/lum/internal/config"
	"github.com/Wolfx56/lum/internal/store"
)

const apps = "apps: []\n"

func newService(t *testing.T, serverYAML string) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "server.yaml", serverYAML)
	write(t, dir, "apps.yaml", apps)
	holder, err := config.NewHolder(config.Options{Dir: dir, LookupEnv: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "lum.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := New(Options{Holder: holder, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	return svc, dir
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReloadRebuildsOnlyWhatChanged(t *testing.T) {
	svc, dir := newService(t, "auth: {mode: none}\nscheduler: {check_cron: \"0 7 * * *\"}\n")
	gh, gl, sched := svc.github.Load(), svc.gitlab.Load(), svc.sched

	// Unrelated change: the upstream clients (and their caches) and the scheduler are kept.
	write(t, dir, "server.yaml", "auth: {mode: none}\nscheduler: {check_cron: \"0 7 * * *\", concurrency: 3}\n")
	if err := svc.Reload(); err != nil {
		t.Fatal(err)
	}
	if svc.github.Load() != gh || svc.gitlab.Load() != gl || svc.sched != sched {
		t.Error("components must be kept when their settings did not change")
	}

	// New cron and cache TTLs: all rebuilt.
	write(t, dir, "server.yaml", "auth: {mode: none}\nscheduler: {check_cron: \"0 8 * * *\"}\ngithub: {cache_ttl: 1m}\ngitlab: {cache_ttl: 1m}\n")
	if err := svc.Reload(); err != nil {
		t.Fatal(err)
	}
	if svc.github.Load() == gh || svc.gitlab.Load() == gl || svc.sched == sched {
		t.Error("GitHub, GitLab clients and scheduler must be rebuilt")
	}
	if h := svc.NextCheck().Hour(); h != 8 {
		t.Errorf("next check at %dh, want 8h", h)
	}

	// New GitLab instance URL: the GitLab client is rebuilt with it.
	gl = svc.gitlab.Load()
	write(t, dir, "server.yaml", "auth: {mode: none}\nscheduler: {check_cron: \"0 8 * * *\"}\ngithub: {cache_ttl: 1m}\ngitlab: {cache_ttl: 1m, url: \"https://gitlab.example.com/\"}\n")
	if err := svc.Reload(); err != nil {
		t.Fatal(err)
	}
	if svc.gitlab.Load() == gl {
		t.Error("GitLab client must be rebuilt when gitlab.url changes")
	}
	if got := svc.GitLabURL(); got != "https://gitlab.example.com" {
		t.Errorf("GitLabURL() = %q, want https://gitlab.example.com", got)
	}
}

func TestFailedReloadKeepsEverything(t *testing.T) {
	svc, dir := newService(t, "auth: {mode: none}\n")
	sched := svc.sched
	write(t, dir, "server.yaml", "auth: {mode: none}\nscheduler: {check_cron: \"not a cron\"}\n")
	var verr *config.ValidationError
	if err := svc.Reload(); !errors.As(err, &verr) {
		t.Fatalf("want a validation error, got %v", err)
	}
	if svc.sched != sched || svc.Config().Scheduler.CheckCron != config.DefaultCheckCron {
		t.Error("a failed reload must not change anything")
	}
}

func TestCheckAllIsExclusive(t *testing.T) {
	svc, _ := newService(t, "auth: {mode: none}\n")
	svc.fullCheck.Store(true) // simulate a running check
	if _, err := svc.CheckAll(context.Background()); !errors.Is(err, ErrCheckRunning) {
		t.Fatalf("want ErrCheckRunning, got %v", err)
	}
	svc.fullCheck.Store(false)
	if _, err := svc.CheckAll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestLatestRoutesGitLabUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() == "/api/v4/projects/a%2Fb/releases?per_page=30" {
			_, _ = w.Write([]byte(`[{"tag_name":"1.2.3","name":"1.2.3"}]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	svc, _ := newService(t, "auth: {mode: none}\ngitlab: {url: \""+srv.URL+"\"}\n")

	rel, err := svc.Latest(context.Background(), config.Upstream{Type: config.UpstreamGitLab, Repo: "a/b", TagRegex: config.DefaultTagRegex})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "1.2.3" {
		t.Errorf("version = %q, want 1.2.3", rel.Version)
	}
}
