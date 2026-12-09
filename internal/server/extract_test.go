package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gzTar(t *testing.T, write func(tw *tar.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write(tw)
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func writeReg(t *testing.T, tw *tar.Writer, name, content string) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatalf("header %s: %v", name, err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func writeDir(t *testing.T, tw *tar.Writer, name string) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
		t.Fatalf("dir header %s: %v", name, err)
	}
}

func TestExtractBundleOK(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "./index.html", "<html></html>")
		writeReg(t, tw, "assets/app.js", "console.log(1)")
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 10<<20); err != nil {
		t.Fatalf("extractBundle: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "index.html")); err != nil {
		t.Fatalf("index.html missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "assets", "app.js")); err != nil {
		t.Fatalf("assets/app.js missing: %v", err)
	}
}

// TestExtractBundleAcceptsDotSlashLayout воспроизводит `tar -czf b.tgz -C dist .` —
// GNU tar пишет корень как "./", каталоги как "assets/", а файлы как "./index.html".
func TestExtractBundleAcceptsDotSlashLayout(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeDir(t, tw, "./")
		writeReg(t, tw, "./index.html", "<html></html>")
		writeDir(t, tw, "./assets/")
		writeReg(t, tw, "./assets/app.js", "console.log(1)")
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 10<<20); err != nil {
		t.Fatalf("extractBundle: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "index.html")); err != nil {
		t.Fatalf("index.html missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "assets", "app.js")); err != nil {
		t.Fatalf("assets/app.js missing: %v", err)
	}
}

func TestExtractBundleCountsDirsTowardFileCap(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "index.html", "<html></html>")
		for i := 0; i < maxBundleFiles; i++ {
			writeDir(t, tw, fmt.Sprintf("d%d/", i))
		}
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 50<<20); err == nil {
		t.Fatal("expected error: directory entries should count toward the file cap too")
	}
}

func TestExtractBundleRejectsDotDot(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "index.html", "<html></html>")
		writeReg(t, tw, "../evil.txt", "pwned")
	})
	dest := t.TempDir()
	err := extractBundle(bytes.NewReader(data), dest, 10<<20)
	if err == nil {
		t.Fatal("expected error for .. path, got nil")
	}
	if _, statErr := os.Stat(filepath.Join(dest, "..", "evil.txt")); statErr == nil {
		t.Fatal("evil.txt escaped the destination directory")
	}
}

func TestExtractBundleRejectsAbsolutePath(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "index.html", "<html></html>")
		writeReg(t, tw, "/etc/passwd", "pwned")
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 10<<20); err == nil {
		t.Fatal("expected error for absolute path, got nil")
	}
}

func TestExtractBundleRejectsSymlink(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "index.html", "<html></html>")
		if err := tw.WriteHeader(&tar.Header{
			Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd",
		}); err != nil {
			t.Fatalf("symlink header: %v", err)
		}
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 10<<20); err == nil {
		t.Fatal("expected error for symlink entry, got nil")
	}
}

func TestExtractBundleRejectsHardlink(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "index.html", "<html></html>")
		if err := tw.WriteHeader(&tar.Header{
			Name: "link", Typeflag: tar.TypeLink, Linkname: "index.html",
		}); err != nil {
			t.Fatalf("hardlink header: %v", err)
		}
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 10<<20); err == nil {
		t.Fatal("expected error for hardlink entry, got nil")
	}
}

func TestExtractBundleRejectsOversize(t *testing.T) {
	big := strings.Repeat("a", 200)
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "index.html", big)
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 100); err == nil {
		t.Fatal("expected error for oversized bundle, got nil")
	}
}

func TestExtractBundleRequiresIndexHTML(t *testing.T) {
	data := gzTar(t, func(tw *tar.Writer) {
		writeReg(t, tw, "about.html", "<html></html>")
	})
	dest := t.TempDir()
	if err := extractBundle(bytes.NewReader(data), dest, 10<<20); err == nil {
		t.Fatal("expected error for missing index.html, got nil")
	}
}

func TestExtractBundleNotGzip(t *testing.T) {
	dest := t.TempDir()
	if err := extractBundle(strings.NewReader("not a gzip stream"), dest, 10<<20); err == nil {
		t.Fatal("expected error for non-gzip input, got nil")
	}
}
