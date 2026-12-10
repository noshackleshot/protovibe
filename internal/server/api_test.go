package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func demoBundle(t *testing.T) []byte {
	return tarGZ(t, map[string]string{"index.html": "<html><body>demo</body></html>"})
}

func TestAPIRequiresAuth(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/api/protos", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/protos", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", rec.Code)
	}
}

func TestUploadVersionCreatesProto(t *testing.T) {
	app := newTestApp(t)
	rec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Slug, Token, URL, VersionURL, ContentURL string
		Version                                  int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Slug != "demo-proto" || out.Version != 1 || out.Token == "" {
		t.Fatalf("unexpected response: %+v", out)
	}
	if !strings.Contains(out.URL, out.Token) {
		t.Fatalf("url should contain token: %+v", out)
	}
}

func TestUploadVersionRejectsBadSlug(t *testing.T) {
	app := newTestApp(t)
	rec := uploadVersion(t, app, "Bad_Slug", basicManifest(), demoBundle(t))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad slug, got %d", rec.Code)
	}
}

func TestUploadVersionRejectsBadManifest(t *testing.T) {
	app := newTestApp(t)
	rec := uploadVersion(t, app, "demo-proto", `{"title":"no project or screens"}`, demoBundle(t))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for incomplete manifest, got %d", rec.Code)
	}
}

func TestUploadSecondVersionIncrementsN(t *testing.T) {
	app := newTestApp(t)
	rec1 := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	if rec1.Code != http.StatusCreated {
		t.Fatalf("first upload failed: %d %s", rec1.Code, rec1.Body.String())
	}
	rec2 := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	if rec2.Code != http.StatusCreated {
		t.Fatalf("second upload failed: %d %s", rec2.Code, rec2.Body.String())
	}
	var out struct{ Version int }
	_ = json.Unmarshal(rec2.Body.Bytes(), &out)
	if out.Version != 2 {
		t.Fatalf("expected version 2, got %d", out.Version)
	}
}

func TestListGetRotateArchiveProto(t *testing.T) {
	app := newTestApp(t)
	uploadRec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	var uploaded struct{ Token string }
	_ = json.Unmarshal(uploadRec.Body.Bytes(), &uploaded)

	// list
	req := httptest.NewRequest(http.MethodGet, "/api/protos", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: expected 200, got %d", rec.Code)
	}
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 {
		t.Fatalf("expected 1 proto in list, got %d", len(list))
	}

	// get
	req = httptest.NewRequest(http.MethodGet, "/api/protos/demo-proto", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get: expected 200, got %d", rec.Code)
	}

	// rotate
	req = httptest.NewRequest(http.MethodPost, "/api/protos/demo-proto/rotate", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate: expected 200, got %d", rec.Code)
	}
	var rotated struct{ Token string }
	_ = json.Unmarshal(rec.Body.Bytes(), &rotated)
	if rotated.Token == "" || rotated.Token == uploaded.Token {
		t.Fatalf("rotate should return a fresh token, got %q (old %q)", rotated.Token, uploaded.Token)
	}

	// old token must be dead now
	req = httptest.NewRequest(http.MethodGet, "/p/"+uploaded.Token, nil)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("old token should 404 after rotate, got %d", rec.Code)
	}

	// archive
	req = httptest.NewRequest(http.MethodDelete, "/api/protos/demo-proto", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("archive: expected 204, got %d", rec.Code)
	}

	// new token must 404 now that proto is archived
	req = httptest.NewRequest(http.MethodGet, "/p/"+rotated.Token, nil)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("archived proto viewer should 404, got %d", rec.Code)
	}
}

func TestUploadToArchivedSlugConflict(t *testing.T) {
	app := newTestApp(t)
	rec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup upload failed: %d %s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/protos/demo-proto", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	archiveRec := httptest.NewRecorder()
	app.routes().ServeHTTP(archiveRec, req)
	if archiveRec.Code != http.StatusNoContent {
		t.Fatalf("archive setup failed: %d", archiveRec.Code)
	}

	rec = uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for upload to archived slug, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestResolveComment(t *testing.T) {
	app := newTestApp(t)
	uploadRec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	var uploaded struct{ Token string }
	_ = json.Unmarshal(uploadRec.Body.Bytes(), &uploaded)

	body := strings.NewReader(`{"version":1,"screen":"home","x":0.5,"y":100,"text":"looks off","author":"reviewer"}`)
	req := httptest.NewRequest(http.MethodPost, "/p/"+uploaded.Token+"/comments", body)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create comment: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created Comment
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	req = httptest.NewRequest(http.MethodPost, "/api/comments/"+created.ID+"/resolve",
		strings.NewReader(`{"reply":"fixed in v2"}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resolved Comment
	_ = json.Unmarshal(rec.Body.Bytes(), &resolved)
	if resolved.Status != CommentResolved || resolved.Reply != "fixed in v2" {
		t.Fatalf("unexpected resolved comment: %+v", resolved)
	}
}

func TestAPICommentsExposeTarget(t *testing.T) {
	app, token := setupDemoProto(t)
	if rec := postComment(app, token, commentWithTarget); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/protos/demo-proto/comments?status=open", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	var list []Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	checkTarget(t, list[0])
}

func TestAPICommentRepliesAndPurge(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := postComment(app, token, `{"version":1,"screen":"home","x":0.4,"y":80,"text":"Уточним кнопку?","author":"Алина"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var c Comment
	_ = json.Unmarshal(rec.Body.Bytes(), &c)

	req := httptest.NewRequest(http.MethodPost, "/api/comments/"+c.ID+"/replies",
		strings.NewReader(`{"author":"Агент","text":"Готовлю две ветки для сравнения."}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("api reply: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/protos/demo-proto/comments?status=open", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	var list []Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 || len(list[0].Replies) != 1 {
		t.Fatalf("unexpected api comments: %d %s", rec.Code, rec.Body.String())
	}
	if list[0].Replies[0].Author != "Агент" {
		t.Fatalf("unexpected reply author: %+v", list[0].Replies[0])
	}

	proto := mustProto(t, app, "demo-proto")
	if err := app.st.PurgeProto(proto.ID); err != nil {
		t.Fatalf("purge: %v", err)
	}
	var left int
	_ = app.st.db.QueryRow(`SELECT COUNT(*) FROM comment_replies`).Scan(&left)
	if left != 0 {
		t.Fatalf("expected 0 replies after PurgeProto, got %d", left)
	}
}
