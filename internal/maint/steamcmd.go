package maint

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// AppID is the Palworld Dedicated Server's Steam app.
const AppID = 2394010

// SteamCMD downloads and drives Valve's SteamCMD.
type SteamCMD struct{ Dir string }

func (s SteamCMD) exe() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(s.Dir, "steamcmd.exe")
	}
	return filepath.Join(s.Dir, "steamcmd.sh")
}

// Install downloads SteamCMD from Valve on first use.
func (s SteamCMD) Install(ctx context.Context) error {
	if _, err := os.Stat(s.exe()); err == nil {
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	url := "https://steamcdn-a.akamaihd.net/client/installer/steamcmd_linux.tar.gz"
	if runtime.GOOS == "windows" {
		url = "https://steamcdn-a.akamaihd.net/client/installer/steamcmd.zip"
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("download SteamCMD: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download SteamCMD: %s", resp.Status)
	}
	tmp := filepath.Join(s.Dir, "steamcmd.download")
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(resp.Body, 100<<20))
	f.Close()
	defer os.Remove(tmp)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := unzipFlat(tmp, s.Dir); err != nil {
			return err
		}
		return verifyValveSignature(ctx, s.exe())
	}
	return untarGz(tmp, s.Dir)
}

// verifyValveSignature refuses steamcmd.exe unless Windows says Valve signed it.
func verifyValveSignature(ctx context.Context, exe string) error {
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-Command",
		fmt.Sprintf(`$s = Get-AuthenticodeSignature '%s'; "$($s.Status)|$($s.SignerCertificate.Subject)"`, strings.ReplaceAll(exe, "'", "''"))).Output()
	if err == nil && strings.HasPrefix(string(out), "Valid|") && strings.Contains(string(out), "Valve") {
		return nil
	}
	os.Remove(exe)
	return fmt.Errorf("steamcmd.exe failed its signature check: %s", strings.TrimSpace(string(out)))
}

func unzipFlat(src, dest string) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		if f.FileInfo().IsDir() || strings.Contains(f.Name, "..") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(filepath.Join(dest, filepath.Base(f.Name)))
		if err == nil {
			_, err = io.Copy(out, rc)
			out.Close()
		}
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func untarGz(src, dest string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(h.Name)
		if strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			continue
		}
		p := filepath.Join(dest, name)
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o755|0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, tr)
			out.Close()
			if err != nil {
				return err
			}
		}
	}
}

func (s SteamCMD) run(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, s.exe(), args...).CombinedOutput()
	return string(out), err
}

var publicBuildRe = regexp.MustCompile(`"branches"\s*\{\s*"public"\s*\{\s*"buildid"\s*"(\d+)"`)

// LatestBuild asks Steam for the public branch's build id.
func (s SteamCMD) LatestBuild(ctx context.Context) (int64, error) {
	if err := s.Install(ctx); err != nil {
		return 0, err
	}
	// SteamCMD updates itself on the first run and may print nothing useful, so try twice
	for i := 0; i < 2; i++ {
		out, _ := s.run(ctx, "+login", "anonymous", "+app_info_update", "1", "+app_info_print", strconv.Itoa(AppID), "+quit")
		if m := publicBuildRe.FindStringSubmatch(out); m != nil {
			return strconv.ParseInt(m[1], 10, 64)
		}
	}
	return 0, fmt.Errorf("could not read the latest build from SteamCMD")
}

var buildIDRe = regexp.MustCompile(`"buildid"\s+"(\d+)"`)

// InstalledBuild reads the newest build id from the server's app manifests (Steam client
// and SteamCMD each keep one).
func InstalledBuild(palDir string) int64 {
	name := fmt.Sprintf("appmanifest_%d.acf", AppID)
	best := int64(0)
	for _, m := range []string{filepath.Join(palDir, "steamapps", name), filepath.Join(filepath.Dir(filepath.Dir(palDir)), name)} {
		data, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		if mm := buildIDRe.FindStringSubmatch(string(data)); mm != nil {
			if n, _ := strconv.ParseInt(mm[1], 10, 64); n > best {
				best = n
			}
		}
	}
	return best
}

// Update installs the latest server files; the server must be stopped.
func (s SteamCMD) Update(ctx context.Context, palDir string) error {
	if err := s.Install(ctx); err != nil {
		return err
	}
	out, err := s.run(ctx, "+force_install_dir", palDir, "+login", "anonymous", "+app_update", strconv.Itoa(AppID), "validate", "+quit")
	if !strings.Contains(out, fmt.Sprintf("Success! App '%d' fully installed", AppID)) {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) > 3 {
			lines = lines[len(lines)-3:]
		}
		return fmt.Errorf("SteamCMD update failed (%v): %s", err, strings.Join(lines, " "))
	}
	return nil
}
