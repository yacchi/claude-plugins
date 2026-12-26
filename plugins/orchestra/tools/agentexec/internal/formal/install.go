package formal

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

// Install fetches every part of t for this platform and unpacks it into Dir.
// The tree is built in a temporary sibling directory and renamed into place
// only when every part succeeded, so a directory at Dir is always complete.
// A directory that is already there is left alone and nothing is fetched.
func Install(ctx context.Context, t Tool, log io.Writer) error {
	if log == nil {
		log = io.Discard
	}
	parts := t.Parts(runtime.GOOS, runtime.GOARCH)
	if parts == nil {
		return fmt.Errorf("no build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	dir := Dir(t.Info().ID, t.Version())
	if installDone(dir) {
		return nil
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	// The lock serialises installers of one version; the second one finds the
	// directory complete once the first has renamed it into place.
	unlock, err := fsutil.Lock(dir+".lock", fsutil.Exclusive, -1)
	if err != nil {
		return err
	}
	defer unlock()
	if installDone(dir) {
		return nil
	}
	tmp, err := os.MkdirTemp(parent, filepath.Base(dir)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, p := range parts {
		if err := installPart(ctx, p, tmp, parent, filepath.Base(dir), log); err != nil {
			return err
		}
	}
	return os.Rename(tmp, dir)
}

// installDone reports whether dir already holds an installed tool.
func installDone(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && fi.IsDir()
}

// installPart fetches one part and unpacks it below root, then makes its Exec
// files executable.
func installPart(ctx context.Context, p Part, root, parent, base string, log io.Writer) error {
	switch p.Kind {
	case "npm", "zip", "tgz":
	default:
		return fmt.Errorf("%s: unknown kind %s", p.Name, p.Kind)
	}
	if p.Into != "" && !filepath.IsLocal(filepath.FromSlash(p.Into)) {
		return fmt.Errorf("%s: unsafe archive member %s", p.Name, p.Into)
	}
	target := filepath.Join(root, filepath.FromSlash(p.Into))
	fmt.Fprintf(log, "%s %s %d bytes\n", p.Name, p.Source, p.Bytes)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return installIOErr(p.Name, err)
	}
	var err error
	if p.Kind == "npm" {
		err = installNpm(ctx, p, target)
	} else {
		err = installArchive(ctx, p, target, parent, base)
	}
	if err != nil {
		return err
	}
	for _, e := range p.Exec {
		if !filepath.IsLocal(filepath.FromSlash(e)) {
			return fmt.Errorf("%s: unsafe archive member %s", p.Name, e)
		}
		if err := os.Chmod(filepath.Join(target, filepath.FromSlash(e)), 0o755); err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("%s: exec file missing: %s", p.Name, e)
			}
			return installIOErr(p.Name, err)
		}
	}
	return nil
}

// installNpm installs the package with npm into target. The output tail is the
// reason when npm fails; a start error has no output and is reported as itself.
func installNpm(ctx context.Context, p Part, target string) error {
	cmd := exec.CommandContext(ctx, "npm", "install", "--prefix", target, "--no-fund", "--no-audit", p.Source)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := err.Error()
		if s := strings.TrimSpace(string(out)); s != "" {
			r := []rune(s)
			if len(r) > 500 {
				r = r[len(r)-500:]
			}
			msg = string(r)
		}
		return fmt.Errorf("%s: npm: %s", p.Name, msg)
	}
	return nil
}

// installArchive downloads a zip or tar.gz part, checks its SHA-256 before any
// byte is unpacked, and unpacks it below target. The download is removed once
// it has been unpacked or refused.
func installArchive(ctx context.Context, p Part, target, parent, base string) error {
	file, err := installFetch(ctx, p, parent, base+".dl-")
	if err != nil {
		return err
	}
	defer os.Remove(file)
	u := &installUnpack{part: p, target: target, seen: map[string]bool{}}
	if p.Only != nil {
		u.only = map[string]bool{}
		for _, n := range p.Only {
			u.only[n] = true
		}
	}
	if p.Kind == "zip" {
		err = u.installZip(file)
	} else {
		err = u.installTgz(file)
	}
	if err != nil {
		return err
	}
	return u.installFinish()
}

// installFetch downloads p into a temporary file in parent and returns its
// path. The digest is compared while the body streams to disk; a mismatch
// removes the file.
func installFetch(ctx context.Context, p Part, parent, prefix string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Source, nil)
	if err != nil {
		return "", installIOErr(p.Name, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", installIOErr(p.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: download failed: HTTP %d", p.Name, resp.StatusCode)
	}
	f, err := os.CreateTemp(parent, prefix+"*")
	if err != nil {
		return "", installIOErr(p.Name, err)
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", installIOErr(p.Name, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, p.SHA256) {
		os.Remove(f.Name())
		return "", fmt.Errorf("%s: sha256 mismatch: got %s, want %s", p.Name, got, p.SHA256)
	}
	return f.Name(), nil
}

// installIOErr prefixes an I/O error with the part name. It returns nil for nil.
func installIOErr(part string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", part, err)
}

// installLink is a symlink or hard link to create once every file exists. rel
// and target are slash-separated and already stripped; target is the link's
// text for a symlink and the member it points at for a hard link.
type installLink struct {
	rel    string
	target string
	hard   bool
}

// installUnpack holds the state of one archive's unpacking.
type installUnpack struct {
	part   Part
	target string
	// only is the set of Part.Only names, nil when every member is kept.
	only map[string]bool
	// seen records the Only names the archive holds.
	seen  map[string]bool
	links []installLink
}

// installClean checks a header name and returns it cleaned. Absolute names
// and names with a ".." element are refused, and so is anything that is not a
// local path after cleaning.
func installClean(part, name string) (string, error) {
	if path.IsAbs(name) || filepath.IsAbs(name) {
		return "", fmt.Errorf("%s: unsafe archive member %s", part, name)
	}
	for _, e := range strings.Split(name, "/") {
		if e == ".." {
			return "", fmt.Errorf("%s: unsafe archive member %s", part, name)
		}
	}
	clean := path.Clean(name)
	if !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", fmt.Errorf("%s: unsafe archive member %s", part, name)
	}
	return clean, nil
}

// installStrip drops the first strip elements of a cleaned name. ok is false
// when nothing is left, which is how a member that is only the stripped top
// directory is skipped.
func installStrip(clean string, strip int) (string, bool) {
	if clean == "." {
		return "", false
	}
	elems := strings.Split(clean, "/")
	if len(elems) <= strip {
		return "", false
	}
	return strings.Join(elems[strip:], "/"), true
}

// installMember handles one archive member. kind is 'd' for a directory, 'f' for a
// installFile (body holds its content), 'l' for a symlink (link is its target) and 'h'
// for a hard link (link names the member it points at). Symlinks and hard
// links are only recorded here and created by finish.
func (u *installUnpack) installMember(name string, kind byte, mode fs.FileMode, link string, body io.Reader) error {
	clean, err := installClean(u.part.Name, name)
	if err != nil {
		return err
	}
	if u.only != nil {
		u.seen[name] = true
		if !u.only[name] {
			return nil
		}
	}
	rel, ok := installStrip(clean, u.part.Strip)
	if !ok {
		return nil
	}
	switch kind {
	case 'd':
		return installIOErr(u.part.Name, os.MkdirAll(filepath.Join(u.target, filepath.FromSlash(rel)), 0o755))
	case 'f':
		return u.installFile(rel, mode, body)
	case 'l':
		u.links = append(u.links, installLink{rel: rel, target: link})
	case 'h':
		c, err := installClean(u.part.Name, link)
		if err != nil {
			return err
		}
		t, ok := installStrip(c, u.part.Strip)
		if !ok {
			return fmt.Errorf("%s: unsafe archive member %s", u.part.Name, link)
		}
		u.links = append(u.links, installLink{rel: rel, target: t, hard: true})
	}
	return nil
}

// installFile writes one regular file. Its executable bit follows the archive header.
func (u *installUnpack) installFile(rel string, mode fs.FileMode, body io.Reader) error {
	dst := filepath.Join(u.target, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return installIOErr(u.part.Name, err)
	}
	perm := fs.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return installIOErr(u.part.Name, err)
	}
	_, err = io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return installIOErr(u.part.Name, err)
}

// installZip unpacks a zip archive into the target.
func (u *installUnpack) installZip(file string) error {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return installIOErr(u.part.Name, err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		mode := f.Mode()
		switch {
		case mode&fs.ModeSymlink != 0:
			rc, err := f.Open()
			if err != nil {
				return installIOErr(u.part.Name, err)
			}
			b, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return installIOErr(u.part.Name, err)
			}
			err = u.installMember(f.Name, 'l', 0, string(b), nil)
			if err != nil {
				return err
			}
		case mode.IsDir():
			if err := u.installMember(f.Name, 'd', mode, "", nil); err != nil {
				return err
			}
		default:
			rc, err := f.Open()
			if err != nil {
				return installIOErr(u.part.Name, err)
			}
			err = u.installMember(f.Name, 'f', mode, "", rc)
			rc.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// installTgz unpacks a gzipped tar archive into the target. Header types other than
// directory, regular file, symlink and hard link (extended headers, for
// example) carry no files and are skipped.
func (u *installUnpack) installTgz(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return installIOErr(u.part.Name, err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return installIOErr(u.part.Name, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return installIOErr(u.part.Name, err)
		}
		mode := fs.FileMode(hdr.Mode)
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = u.installMember(hdr.Name, 'd', mode, "", nil)
		case tar.TypeReg:
			err = u.installMember(hdr.Name, 'f', mode, "", tr)
		case tar.TypeSymlink:
			err = u.installMember(hdr.Name, 'l', mode, hdr.Linkname, nil)
		case tar.TypeLink:
			err = u.installMember(hdr.Name, 'h', mode, hdr.Linkname, nil)
		default:
			continue
		}
		if err != nil {
			return err
		}
	}
}

// installFinish checks that every Only name was in the archive, then creates the
// links and makes sure none of them reaches outside the part's directory.
// Links come after every file, so a file below a symlink member has already
// made a real directory where the link must go, and that is refused.
func (u *installUnpack) installFinish() error {
	for _, n := range u.part.Only {
		if !u.seen[n] {
			return fmt.Errorf("%s: member not in archive: %s", u.part.Name, n)
		}
	}
	root, err := filepath.EvalSymlinks(u.target)
	if err != nil {
		return installIOErr(u.part.Name, err)
	}
	for _, l := range u.links {
		dst := filepath.Join(u.target, filepath.FromSlash(l.rel))
		if err := u.installRefuseBelowLink(l.rel); err != nil {
			return err
		}
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("%s: unsafe archive member %s", u.part.Name, l.rel)
		} else if !os.IsNotExist(err) {
			return installIOErr(u.part.Name, err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return installIOErr(u.part.Name, err)
		}
		if l.hard {
			src := filepath.Join(u.target, filepath.FromSlash(l.target))
			if err := os.Link(src, dst); err != nil {
				return installIOErr(u.part.Name, err)
			}
			continue
		}
		if path.IsAbs(l.target) || filepath.IsAbs(l.target) {
			return fmt.Errorf("%s: unsafe archive member %s", u.part.Name, l.rel)
		}
		joined := filepath.Join(filepath.Dir(dst), filepath.FromSlash(l.target))
		inside, err := filepath.Rel(u.target, joined)
		if err != nil || !filepath.IsLocal(inside) {
			return fmt.Errorf("%s: unsafe archive member %s", u.part.Name, l.rel)
		}
		if err := os.Symlink(l.target, dst); err != nil {
			return installIOErr(u.part.Name, err)
		}
	}
	for _, l := range u.links {
		if l.hard {
			continue
		}
		resolved, err := filepath.EvalSymlinks(filepath.Join(u.target, filepath.FromSlash(l.rel)))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return installIOErr(u.part.Name, err)
		}
		inside, err := filepath.Rel(root, resolved)
		if err != nil || !filepath.IsLocal(inside) {
			return fmt.Errorf("%s: unsafe archive member %s", u.part.Name, l.rel)
		}
	}
	return nil
}

// installRefuseBelowLink refuses a link whose parent path runs through a symlink
// created earlier for this part, since writing there would reach outside the
// tree through the link.
func (u *installUnpack) installRefuseBelowLink(rel string) error {
	elems := strings.Split(rel, "/")
	for i := 1; i < len(elems); i++ {
		anc := filepath.Join(u.target, filepath.FromSlash(strings.Join(elems[:i], "/")))
		fi, err := os.Lstat(anc)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return installIOErr(u.part.Name, err)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: unsafe archive member %s", u.part.Name, rel)
		}
	}
	return nil
}
