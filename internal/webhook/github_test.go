package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deploycontrol/internal/config"
	"deploycontrol/internal/dispatch"
	"deploycontrol/internal/store"
)

func signPayload(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newTestWebhookHandler(t *testing.T, sites ...config.Site) (*Handler, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &config.Config{Sites: sites}
	disp := dispatch.New(cfg, st, nil)
	return &Handler{Cfg: cfg, Store: st, Disp: disp}, st
}

func postWebhook(t *testing.T, h *Handler, site, secret, event, delivery string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github/"+site, bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", signPayload(secret, body))
	h.ServeHTTP(rec, req)
	return rec
}

func TestWebhookRefRegexTagMatching(t *testing.T) {
	const secret = "test-secret"
	commitSHA := strings.Repeat("a", 40)
	tagObjSHA := strings.Repeat("b", 40)
	zeroSHA := strings.Repeat("0", 40)

	h, st := newTestWebhookHandler(t, config.Site{
		Name:          "upix-web",
		Repo:          "https://github.com/xihale/upix",
		Branch:        "main",
		RefRegex:      `^refs/tags/web-v[0-9]+\.[0-9]+\.[0-9]+$`,
		Script:        "/var/lib/deployd/scripts/run-site",
		WebhookSecret: secret,
	})

	// Branch push is ignored when ref_regex requires stable web-vX.Y.Z tags.
	body, _ := json.Marshal(map[string]any{
		"ref":   "refs/heads/main",
		"after": commitSHA,
	})
	rec := postWebhook(t, h, "upix-web", secret, "push", "del-branch", body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"queued":false`) {
		t.Fatalf("branch push = %d %s, want 200 queued=false", rec.Code, rec.Body.String())
	}

	// Prerelease tag is ignored.
	body, _ = json.Marshal(map[string]any{
		"ref":   "refs/tags/web-v0.2.0-beta.1",
		"after": commitSHA,
	})
	rec = postWebhook(t, h, "upix-web", secret, "push", "del-beta", body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"queued":false`) {
		t.Fatalf("beta tag = %d %s, want 200 queued=false", rec.Code, rec.Body.String())
	}

	// Deleted tag is ignored.
	body, _ = json.Marshal(map[string]any{
		"ref":   "refs/tags/web-v0.2.0",
		"after": zeroSHA,
	})
	rec = postWebhook(t, h, "upix-web", secret, "push", "del-delete", body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"queued":false`) {
		t.Fatalf("deleted tag = %d %s, want 200 queued=false", rec.Code, rec.Body.String())
	}

	// Stable annotated tag queues with tag label as branch and head_commit.id as sha.
	body, _ = json.Marshal(map[string]any{
		"ref":         "refs/tags/web-v0.2.0",
		"after":       tagObjSHA,
		"head_commit": map[string]any{"id": commitSHA},
	})
	rec = postWebhook(t, h, "upix-web", secret, "push", "del-release", body)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":true`) {
		t.Fatalf("stable tag = %d %s, want 202 queued=true", rec.Code, rec.Body.String())
	}

	jobs, total, err := st.ListJobs("upix-web", "", 10, 0)
	if err != nil || total != 1 {
		t.Fatalf("ListJobs = %d %v", total, err)
	}
	if jobs[0].Branch != "web-v0.2.0" || jobs[0].SHA != commitSHA {
		t.Fatalf("queued job = %+v, want branch=web-v0.2.0 sha=%s", jobs[0], commitSHA)
	}

	// Duplicate delivery does not enqueue again.
	rec = postWebhook(t, h, "upix-web", secret, "push", "del-release", body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate delivery"`) {
		t.Fatalf("duplicate = %d %s, want 200 duplicate delivery", rec.Code, rec.Body.String())
	}
}

func TestWebhookReleaseEventHandling(t *testing.T) {
	const secret = "test-secret"
	h, st := newTestWebhookHandler(t,
		config.Site{
			Name:          "push-only",
			Repo:          "https://github.com/xihale/example",
			Branch:        "main",
			Script:        "/var/lib/deployd/scripts/run-site",
			WebhookSecret: secret,
		},
		config.Site{
			Name:          "goke",
			Repo:          "https://github.com/xihale/goke",
			Branch:        "main",
			Events:        []string{"push", "release"},
			Script:        "/var/lib/deployd/scripts/run-site",
			WebhookSecret: secret,
		},
	)

	publishedBody, _ := json.Marshal(map[string]any{
		"action": "published",
		"release": map[string]any{
			"tag_name": "v0.0.1-beta.9",
			"draft":    false,
		},
	})

	// Site without release enabled ignores release webhook.
	rec := postWebhook(t, h, "push-only", secret, "release", "rel-1", publishedBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"queued":false`) {
		t.Fatalf("push-only release = %d %s, want 200 queued=false", rec.Code, rec.Body.String())
	}

	// Redundant prereleased/released and draft/created release actions are ignored.
	for _, action := range []string{"created", "prereleased", "released"} {
		body, _ := json.Marshal(map[string]any{
			"action": action,
			"release": map[string]any{
				"tag_name": "v0.0.1-beta.9",
				"draft":    false,
			},
		})
		rec = postWebhook(t, h, "goke", secret, "release", "rel-ign-"+action, body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"queued":false`) {
			t.Fatalf("%s release = %d %s, want 200 queued=false", action, rec.Code, rec.Body.String())
		}
	}

	draftPublished, _ := json.Marshal(map[string]any{
		"action": "published",
		"release": map[string]any{
			"tag_name": "v0.0.1-beta.9",
			"draft":    true,
		},
	})
	rec = postWebhook(t, h, "goke", secret, "release", "rel-3", draftPublished)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"queued":false`) {
		t.Fatalf("draft release = %d %s, want 200 queued=false", rec.Code, rec.Body.String())
	}

	// Published release queues a release job on site.Branch with empty sha.
	rec = postWebhook(t, h, "goke", secret, "release", "rel-4", publishedBody)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":true`) {
		t.Fatalf("published release = %d %s, want 202 queued=true", rec.Code, rec.Body.String())
	}

	jobs, total, err := st.ListJobs("goke", "", 10, 0)
	if err != nil || total != 1 {
		t.Fatalf("ListJobs = %d %v", total, err)
	}
	if jobs[0].TriggerType != store.TriggerRelease || jobs[0].Branch != "main" || jobs[0].SHA != "" {
		t.Fatalf("queued release job = %+v, want trigger=release branch=main sha=''", jobs[0])
	}

	// Duplicate release delivery is ignored cleanly.
	rec = postWebhook(t, h, "goke", secret, "release", "rel-4", publishedBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate delivery"`) {
		t.Fatalf("duplicate release = %d %s, want 200 duplicate delivery", rec.Code, rec.Body.String())
	}
}

func TestWebhookWatchPathsFiltering(t *testing.T) {
	const secret = "test-secret"
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	sha3 := strings.Repeat("3", 40)

	h, st := newTestWebhookHandler(t, config.Site{
		Name:          "mintcal",
		Repo:          "https://github.com/xihale/goke",
		Branch:        "main",
		Events:        []string{"push", "release"},
		WatchPaths:    []string{"landing/"},
		Script:        "/var/lib/deployd/scripts/run-site",
		WebhookSecret: secret,
	})

	// Push touching only non-landing files is ignored.
	body, _ := json.Marshal(map[string]any{
		"ref":   "refs/heads/main",
		"after": sha1,
		"commits": []map[string]any{
			{"modified": []string{"app/src/main/java/Foo.kt", "README.md"}},
		},
	})
	rec := postWebhook(t, h, "mintcal", secret, "push", "wp-1", body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"no changes in watch_paths"`) {
		t.Fatalf("non-landing push = %d %s, want 200 no changes in watch_paths", rec.Code, rec.Body.String())
	}

	// Push touching landing/ is queued.
	body, _ = json.Marshal(map[string]any{
		"ref":   "refs/heads/main",
		"after": sha2,
		"commits": []map[string]any{
			{"added": []string{"landing/assets/new.png"}},
		},
	})
	rec = postWebhook(t, h, "mintcal", secret, "push", "wp-2", body)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":true`) {
		t.Fatalf("landing push = %d %s, want 202 queued=true", rec.Code, rec.Body.String())
	}

	// Push with empty commits list fails open and queues.
	body, _ = json.Marshal(map[string]any{
		"ref":   "refs/heads/main",
		"after": sha3,
	})
	rec = postWebhook(t, h, "mintcal", secret, "push", "wp-3", body)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":true`) {
		t.Fatalf("empty commits push = %d %s, want 202 queued=true", rec.Code, rec.Body.String())
	}

	// Release event bypasses watch_paths.
	relBody, _ := json.Marshal(map[string]any{
		"action":  "published",
		"release": map[string]any{"tag_name": "v1.0.0", "draft": false},
	})
	rec = postWebhook(t, h, "mintcal", secret, "release", "wp-rel", relBody)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":true`) {
		t.Fatalf("release = %d %s, want 202 queued=true", rec.Code, rec.Body.String())
	}

	_, total, err := st.ListJobs("mintcal", "", 10, 0)
	if err != nil || total != 3 {
		t.Fatalf("ListJobs total = %d err=%v, want 3", total, err)
	}
}

func TestWebhookDebounceCoalescing(t *testing.T) {
	const secret = "test-secret"
	sha1 := strings.Repeat("a", 40)
	sha2 := strings.Repeat("b", 40)
	sha3 := strings.Repeat("c", 40)

	h, st := newTestWebhookHandler(t, config.Site{
		Name:          "mintcal",
		Repo:          "https://github.com/xihale/goke",
		Branch:        "main",
		Events:        []string{"push", "release"},
		WatchPaths:    []string{"landing/"},
		DebounceSec:   300,
		Script:        "/var/lib/deployd/scripts/run-site",
		WebhookSecret: secret,
	})
	h.debounceOverride = 80 * time.Millisecond

	pushLanding := func(delivery, sha string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"ref":     "refs/heads/main",
			"after":   sha,
			"commits": []map[string]any{{"modified": []string{"landing/index.html"}}},
		})
		return postWebhook(t, h, "mintcal", secret, "push", delivery, body)
	}

	// Rapid pushes coalesce into a single job with the latest SHA.
	rec1 := pushLanding("db-1", sha1)
	if rec1.Code != http.StatusAccepted || !strings.Contains(rec1.Body.String(), `"debounced":true`) {
		t.Fatalf("push 1 = %d %s, want 202 debounced=true", rec1.Code, rec1.Body.String())
	}
	time.Sleep(30 * time.Millisecond)
	rec2 := pushLanding("db-2", sha2)
	if rec2.Code != http.StatusAccepted || !strings.Contains(rec2.Body.String(), `"debounced":true`) {
		t.Fatalf("push 2 = %d %s, want 202 debounced=true", rec2.Code, rec2.Body.String())
	}
	// Non-matching push does not overwrite pending SHA or enqueue.
	nonMatch, _ := json.Marshal(map[string]any{
		"ref":     "refs/heads/main",
		"after":   sha3,
		"commits": []map[string]any{{"modified": []string{"app/Foo.kt"}}},
	})
	rec3 := postWebhook(t, h, "mintcal", secret, "push", "db-3", nonMatch)
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), `"no changes in watch_paths"`) {
		t.Fatalf("non-matching push = %d %s, want 200 no changes in watch_paths", rec3.Code, rec3.Body.String())
	}

	// Nothing queued yet while within debounce window.
	if _, total, err := st.ListJobs("mintcal", "", 10, 0); err != nil || total != 0 {
		t.Fatalf("mid-window ListJobs = %d err=%v, want 0", total, err)
	}

	time.Sleep(120 * time.Millisecond)

	jobs, total, err := st.ListJobs("mintcal", "", 10, 0)
	if err != nil || total != 1 {
		t.Fatalf("post-window ListJobs = %d err=%v, want 1", total, err)
	}
	if jobs[0].SHA != sha2 || jobs[0].TriggerType != store.TriggerPush {
		t.Fatalf("debounced job = %+v, want trigger=push sha=%s", jobs[0], sha2)
	}
	if _, isNew, err := st.EnqueuePush("mintcal", "db-2", "main", sha2); err != nil || isNew {
		t.Fatalf("expected db-2 delivery to be recorded as deduplicated, isNew=%v err=%v", isNew, err)
	}
}
