package maint

import (
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// NAS is an SMB share folder such as \\192.168.1.171\backups\palworld.
type NAS struct {
	Path     string
	User     string
	Password string
}

func (n NAS) parse() (host, share, dir string, err error) {
	p := strings.TrimPrefix(strings.ReplaceAll(n.Path, "/", `\`), `\\`)
	parts := strings.SplitN(p, `\`, 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", fmt.Errorf(`NAS path must look like \\server\share\folder`)
	}
	if len(parts) == 3 {
		dir = strings.Trim(parts[2], `\`)
	}
	return parts[0], parts[1], dir, nil
}

// session connects, mounts the share, ensures the folder exists, and calls fn with the
// share and folder path.
func (n NAS) session(fn func(fs *smb2.Share, dir string) error) error {
	host, share, dir, err := n.parse()
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, "445"), 10*time.Second)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", host, err)
	}
	defer conn.Close()
	user, domain := n.User, ""
	if d, u, ok := strings.Cut(n.User, `\`); ok {
		domain, user = d, u
	}
	d := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: user, Password: n.Password, Domain: domain}}
	s, err := d.Dial(conn)
	if err != nil {
		return fmt.Errorf("sign in to %s: %w", host, err)
	}
	defer s.Logoff()
	fs, err := s.Mount(share)
	if err != nil {
		return fmt.Errorf("open share %s: %w", share, err)
	}
	defer fs.Umount()
	smbDir := strings.ReplaceAll(dir, `\`, "/")
	if smbDir != "" {
		if err := fs.MkdirAll(smbDir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	return fn(fs, smbDir)
}

// Test writes and deletes a probe file, and counts existing backups.
func (n NAS) Test() (string, error) {
	var msg string
	err := n.session(func(fs *smb2.Share, dir string) error {
		probe := path.Join(dir, ".palpanel-write-test")
		if err := fs.WriteFile(probe, []byte("ok"), 0o644); err != nil {
			return fmt.Errorf("write test file: %w", err)
		}
		fs.Remove(probe)
		entries, _ := fs.ReadDir(dirOrDot(dir))
		count := 0
		for _, e := range entries {
			if isBackupName(e.Name()) {
				count++
			}
		}
		msg = fmt.Sprintf("Connected to %s and wrote a test file. %d backup(s) there.", n.Path, count)
		return nil
	})
	return msg, err
}

// Upload copies a local file to the share and deletes backups older than keepDays there.
func (n NAS) Upload(local string, keepDays int) error {
	return n.session(func(fs *smb2.Share, dir string) error {
		in, err := os.Open(local)
		if err != nil {
			return err
		}
		defer in.Close()
		dst := path.Join(dir, path.Base(strings.ReplaceAll(local, `\`, "/")))
		out, err := fs.Create(dst)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			fs.Remove(dst)
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		if keepDays > 0 {
			entries, _ := fs.ReadDir(dirOrDot(dir))
			cutoff := time.Now().AddDate(0, 0, -keepDays)
			for _, e := range entries {
				if isBackupName(e.Name()) && e.ModTime().Before(cutoff) {
					fs.Remove(path.Join(dir, e.Name()))
				}
			}
		}
		return nil
	})
}

func dirOrDot(d string) string {
	if d == "" {
		return "."
	}
	return d
}

func isBackupName(name string) bool {
	return strings.HasPrefix(name, "palworld-") && strings.HasSuffix(name, ".zip")
}

// sortNewestFirst orders backup infos newest first.
func sortNewestFirst(list []os.FileInfo) {
	sort.Slice(list, func(i, j int) bool { return list[i].ModTime().After(list[j].ModTime()) })
}
