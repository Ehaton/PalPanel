// Package mods installs Palworld mods: Nexus/Vortex-style archives placed by file
// layout ("manual" mods) and official Workshop packages with an Info.json.
package mods

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
)

// Limits that stop a malicious or broken archive from filling the disk.
const (
	maxTotalBytes = 5 << 30
	maxFiles      = 20000
)

// safePath joins an archive entry name onto dest, rejecting absolute paths and ".." escapes.
func safePath(dest, name string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	if strings.HasPrefix(name, "/") || (len(name) > 1 && name[1] == ':') {
		return "", fmt.Errorf("archive entry %q has an absolute path", name)
	}
	clean := path.Clean(name)
	if clean == "." || clean == "" {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("archive entry %q escapes the destination", name)
	}
	return filepath.Join(dest, filepath.FromSlash(clean)), nil
}

type extractor struct {
	dest  string
	total int64
	count int
}

func (x *extractor) write(name string, isDir bool, r io.Reader) error {
	p, err := safePath(x.dest, name)
	if err != nil || p == "" {
		return err
	}
	if isDir {
		return os.MkdirAll(p, 0o755)
	}
	x.count++
	if x.count > maxFiles {
		return errors.New("archive has too many files")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, maxTotalBytes-x.total+1))
	f.Close()
	x.total += n
	if x.total > maxTotalBytes {
		return errors.New("archive is too large when extracted")
	}
	return err
}

// Extract unpacks a .zip, .rar, or .7z file into dest.
func Extract(archivePath, fileName, dest string) error {
	x := &extractor{dest: dest}
	var err error
	switch ext := strings.ToLower(filepath.Ext(fileName)); ext {
	case ".zip":
		err = extractZip(archivePath, x)
	case ".rar":
		err = extractRar(archivePath, x)
	case ".7z":
		err = extract7z(archivePath, x)
	default:
		return fmt.Errorf("unsupported file type %q; upload a .zip, .rar, or .7z", ext)
	}
	if err != nil {
		return fmt.Errorf("could not extract %s (is the download complete?): %w", fileName, err)
	}
	if x.count == 0 {
		return fmt.Errorf("%s is empty (the download may be incomplete)", fileName)
	}
	return nil
}

func extractZip(p string, x *extractor) error {
	r, err := zip.OpenReader(p)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = x.write(f.Name, f.FileInfo().IsDir(), rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func extractRar(p string, x *extractor) error {
	r, err := rardecode.OpenReader(p)
	if err != nil {
		return err
	}
	defer r.Close()
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := x.write(h.Name, h.IsDir, r); err != nil {
			return err
		}
	}
}

func extract7z(p string, x *extractor) error {
	r, err := sevenzip.OpenReader(p)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = x.write(f.Name, f.FileInfo().IsDir(), rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
