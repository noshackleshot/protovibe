package server

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxBundleFiles = 2000

// extractBundle распаковывает tar.gz в destDir, которая должна существовать
// и быть пустой. Принимает только обычные файлы и каталоги; абсолютные пути,
// "..", симлинки, хардлинки и файлы устройств отклоняются. Суммарный
// нераспакованный размер ограничен maxBytes.
func extractBundle(r io.Reader, destDir string, maxBytes int64) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("не tar.gz: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	budget := maxBytes
	files := 0

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("чтение архива: %w", err)
		}

		rel, ok := safeRelPath(hdr.Name)
		if !ok {
			return fmt.Errorf("небезопасный путь в архиве: %q", hdr.Name)
		}
		if rel == "." {
			continue // запись на сам корень бандла ("." или "./") — не файл
		}

		// Считаем любую запись, не только файлы: иначе лимит обходится
		// миллионом пустых каталогов вместо файлов.
		files++
		if files > maxBundleFiles {
			return fmt.Errorf("в архиве больше %d записей", maxBundleFiles)
		}

		target := filepath.Join(destDir, filepath.FromSlash(rel))

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := writeCapped(target, tr, &budget); err != nil {
				return err
			}
		default:
			return fmt.Errorf("недопустимый тип записи %q в архиве: %v", hdr.Name, hdr.Typeflag)
		}
	}

	if _, err := os.Stat(filepath.Join(destDir, "index.html")); err != nil {
		return fmt.Errorf("в архиве нет index.html в корне")
	}
	return nil
}

func writeCapped(target string, r io.Reader, budget *int64) error {
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	n, err := io.Copy(f, io.LimitReader(r, *budget+1))
	if err != nil {
		return err
	}
	*budget -= n
	if *budget < 0 {
		return fmt.Errorf("бандл превышает лимит размера")
	}
	return nil
}

// safeRelPath проверяет путь записи архива и отклоняет всё, что может
// вырваться за пределы каталога назначения: абсолютные пути и любой
// сегмент "..". Терпит один ведущий "./" и один хвостовой "/" — GNU tar
// (`tar -czf b.tgz -C dist .`) пишет каталоги как "assets/", а корень
// бандла как "./".
func safeRelPath(name string) (string, bool) {
	name = strings.TrimPrefix(name, "./")
	name = strings.TrimSuffix(name, "/")
	if name == "" {
		return ".", true // запись на сам корень бандла — не файл, пропускается выше
	}
	if strings.HasPrefix(name, "/") {
		return "", false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." || seg == "" {
			return "", false
		}
	}
	return name, true
}
