package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

const testToken = "test-ingest-token"

// Боевые 600 000 итераций PBKDF2 делали бы каждый вход в тесте заметным, а тест лимита
// входа — секундным. Формат хеша и путь проверки те же.
func init() { passwordIterations = 1000 }

func newTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{
		Listen: ":0", DBPath: dir + "/proto.db", DataDir: dir,
		IngestToken: testToken, MaxBundleMB: 1, NtfyTopic: "proto",
	}
	app, err := newApp(cfg)
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}
	t.Cleanup(func() { app.st.Close() })
	return app
}

// tarGZ строит tar.gz из карты имя→содержимое (без каталогов — extractBundle
// сам создаёт родительские директории).
func tarGZ(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar write: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func basicManifest() string {
	return `{"project":"demo","title":"Demo","platform":"web","start":"home",
		"screens":[{"id":"home","title":"Главная"}]}`
}

// uploadVersion собирает multipart-запрос на /api/protos/{slug}/versions и
// прогоняет его через роутер приложения.
func uploadVersion(t *testing.T, app *App, slug, manifest string, bundle []byte) *httptest.ResponseRecorder {
	t.Helper()
	return uploadVersionAs(t, app, testToken, slug, manifest, bundle)
}

func uploadVersionAs(t *testing.T, app *App, bearer, slug, manifest string, bundle []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("manifest", manifest); err != nil {
		t.Fatalf("write manifest field: %v", err)
	}
	fw, err := mw.CreateFormFile("bundle", "bundle.tar.gz")
	if err != nil {
		t.Fatalf("create bundle field: %v", err)
	}
	if _, err := fw.Write(bundle); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/protos/"+slug+"/versions", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}
