package formal

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// instTool is a fake tool. Each field that varies between tests is a function
// or a value the test sets before it runs.
type instTool struct {
	id      string
	version string
	means   []string
	parts   func(goos, goarch string) []Part
	locate  func(dir string) (Located, error)
}

func (f *instTool) Info() plan.ToolInfo { return plan.ToolInfo{ID: f.id, Means: f.means} }
func (f *instTool) Version() string     { return f.version }

func (f *instTool) Parts(goos, goarch string) []Part {
	if f.parts == nil {
		return nil
	}
	return f.parts(goos, goarch)
}

func (f *instTool) Locate(dir string) (Located, error) {
	if f.locate == nil {
		return Located{}, &Missing{Tool: f.id, Version: f.version, Why: "not installed", Install: "agent-exec tools install " + f.id}
	}
	return f.locate(dir)
}

func (f *instTool) Check(ctx context.Context, l Located, j Job) []Result { return nil }

// instParts is what the inst-install tool returns; each install test sets it.
var instParts []Part

// nonNilParts is a build for every platform, so that Section does not report
// "no build" for the platform the tests run on.
func instNonNilParts(goos, goarch string) []Part {
	return []Part{{Name: "c", Kind: "zip", Bytes: 3000000}}
}

var instOnce sync.Once

// instRegister registers the fakes once for the test binary.
func instRegister() {
	instOnce.Do(func() {
		Register(&instTool{id: "inst-install", version: "1.0", means: []string{"proof"},
			parts: func(string, string) []Part { return instParts }})
		Register(&instTool{id: "inst-fake", version: "1.0", means: []string{"pbt"},
			parts: func(goos, goarch string) []Part {
				if goos == "darwin" && goarch == "amd64" {
					return []Part{{Name: "a", Kind: "zip", Bytes: 5000000}, {Name: "b", Kind: "zip", Bytes: 2400000}}
				}
				return []Part{{Name: "c", Kind: "zip", Bytes: 3000000}}
			},
			locate: func(dir string) (Located, error) {
				return Located{}, &Missing{Tool: "inst-fake", Version: "1.0", Why: "not installed",
					Install: "agent-exec tools install inst-fake", Bytes: 1}
			}})
		Register(&instTool{id: "inst-ready", version: "1.0", means: []string{"judge"},
			parts:  instNonNilParts,
			locate: func(dir string) (Located, error) { return Located{Version: "1.0"}, nil }})
		Register(&instTool{id: "inst-nobuild", version: "1.0"})
	})
}

// instSetup points the state directory at a fresh temporary directory and
// returns the directory the tools install into.
func instSetup(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	instRegister()
	return filepath.Dir(Dir("inst-install", "1.0"))
}

// instInstallTool returns the inst-install tool.
func instInstallTool(t *testing.T) Tool {
	t.Helper()
	tl, ok := Lookup("inst-install")
	if !ok {
		t.Fatal("inst-install is not registered")
	}
	return tl
}

// instAssertClean fails when the tool's directory exists or the parent holds
// any leftover temporary or download file.
func instAssertClean(t *testing.T, parent string) {
	t.Helper()
	if _, err := os.Stat(Dir("inst-install", "1.0")); !os.IsNotExist(err) {
		t.Fatalf("Dir exists after a failed install: %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") || strings.Contains(e.Name(), ".dl-") {
			t.Errorf("leftover %s after a failed install", e.Name())
		}
	}
}

// instMember is one archive member: kind 'd' is a directory, 'f' a file whose
// body is its content, 'l' a symlink whose body is its target, and 'h' a hard
// link whose body names the member it points at.
type instMember struct {
	name string
	kind byte
	body string
	mode fs.FileMode
}

// instPerm returns the member's permission bits, 0o644 when unset.
func instPerm(m instMember) fs.FileMode {
	if m.mode == 0 {
		return 0o644
	}
	return m.mode
}

// instZip builds a zip archive from members.
func instZip(t *testing.T, ms []instMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, m := range ms {
		h := &zip.FileHeader{Name: m.name, Method: zip.Deflate}
		switch m.kind {
		case 'd':
			h.Name += "/"
			h.SetMode(fs.ModeDir | 0o755)
		case 'l':
			h.SetMode(fs.ModeSymlink | 0o777)
		default:
			h.SetMode(instPerm(m))
		}
		fw, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if m.kind != 'd' {
			if _, err := fw.Write([]byte(m.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// instTgz builds a gzipped tar archive from members.
func instTgz(t *testing.T, ms []instMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, m := range ms {
		h := &tar.Header{Name: m.name, Mode: int64(instPerm(m)), Typeflag: tar.TypeReg}
		switch m.kind {
		case 'd':
			h.Name += "/"
			h.Typeflag = tar.TypeDir
			h.Mode = 0o755
		case 'l':
			h.Typeflag = tar.TypeSymlink
			h.Linkname = m.body
		case 'h':
			h.Typeflag = tar.TypeLink
			h.Linkname = m.body
		default:
			h.Size = int64(len(m.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if m.kind == 'f' {
			if _, err := tw.Write([]byte(m.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// instArchive builds an archive of the given kind ("zip" or "tgz").
func instArchive(t *testing.T, kind string, ms []instMember) []byte {
	t.Helper()
	if kind == "zip" {
		return instZip(t, ms)
	}
	return instTgz(t, ms)
}

// instFile is what the test server answers for one path.
type instFile struct {
	status int
	body   []byte
}

// instSrv is an HTTP server whose answers the test sets per path. A path with
// no answer gets 404.
type instSrv struct {
	srv   *httptest.Server
	mu    sync.Mutex
	files map[string]instFile
	hits  atomic.Int64
}

func instServer(t *testing.T) *instSrv {
	t.Helper()
	s := &instSrv{files: map[string]instFile{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.mu.Lock()
		f, ok := s.files[r.URL.Path]
		s.mu.Unlock()
		if !ok {
			f = instFile{status: http.StatusNotFound}
		}
		w.WriteHeader(f.status)
		w.Write(f.body)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// put sets the answer for path.
func (s *instSrv) put(path string, status int, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path] = instFile{status: status, body: body}
}

// url is the full URL of path on this server.
func (s *instSrv) url(path string) string { return s.srv.URL + path }

// instSum is the hex SHA-256 of b.
func instSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// instPart is a part of kind that fetches url, whose body is b.
func instPart(kind, url string, b []byte) Part {
	return Part{Name: "main", Kind: kind, Source: url, SHA256: instSum(b), Bytes: int64(len(b))}
}

// instPkg is the member list the archive option tests unpack.
func instPkg() []instMember {
	return []instMember{
		{name: "pkg", kind: 'd'},
		{name: "pkg/keep.txt", kind: 'f', body: "keep"},
		{name: "pkg/skip.txt", kind: 'f', body: "skip"},
		{name: "pkg/nested/deep.txt", kind: 'f', body: "deep"},
		{name: "pkg/tool", kind: 'f', body: "#!/bin/sh\n", mode: 0o755},
	}
}

func TestInstallWrongDigestLeavesNothing(t *testing.T) {
	parent := instSetup(t)
	srv := instServer(t)
	good := instArchive(t, "zip", instPkg())
	srv.put("/a.zip", http.StatusOK, good)
	p := instPart("zip", srv.url("/a.zip"), good)
	p.SHA256 = strings.Repeat("0", 64)
	instParts = []Part{p}
	tl := instInstallTool(t)

	err := Install(context.Background(), tl, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "main: sha256 mismatch: got ") {
		t.Fatalf("want a sha256 mismatch, got %v", err)
	}
	instAssertClean(t, parent)

	instParts = []Part{instPart("zip", srv.url("/a.zip"), good)}
	if err := Install(context.Background(), tl, io.Discard); err != nil {
		t.Fatalf("next good call: %v", err)
	}
	if _, err := os.Stat(filepath.Join(Dir("inst-install", "1.0"), "pkg", "keep.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestInstallBrokenArchiveLeavesNothing(t *testing.T) {
	parent := instSetup(t)
	srv := instServer(t)
	good := instArchive(t, "tgz", instPkg())
	broken := good[:len(good)/2]
	srv.put("/a.tgz", http.StatusOK, broken)
	instParts = []Part{instPart("tgz", srv.url("/a.tgz"), broken)}
	tl := instInstallTool(t)

	if err := Install(context.Background(), tl, io.Discard); err == nil {
		t.Fatal("a truncated archive installed")
	}
	instAssertClean(t, parent)

	srv.put("/a.tgz", http.StatusOK, good)
	instParts = []Part{instPart("tgz", srv.url("/a.tgz"), good)}
	if err := Install(context.Background(), tl, io.Discard); err != nil {
		t.Fatalf("next good call: %v", err)
	}
}

func TestInstallHTTPErrorLeavesNothing(t *testing.T) {
	parent := instSetup(t)
	srv := instServer(t)
	body := instArchive(t, "zip", instPkg())
	instParts = []Part{instPart("zip", srv.url("/missing.zip"), body)}

	err := Install(context.Background(), instInstallTool(t), io.Discard)
	if err == nil || err.Error() != "main: download failed: HTTP 404" {
		t.Fatalf("want HTTP 404 error, got %v", err)
	}
	instAssertClean(t, parent)
}

func TestInstallRefusesUnsafeMembers(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		members []instMember
		want    string
	}{
		{"zip dot-dot", "zip", []instMember{{name: "../x", kind: 'f', body: "x"}}, "unsafe archive member ../x"},
		{"zip absolute", "zip", []instMember{{name: "/x", kind: 'f', body: "x"}}, "unsafe archive member /x"},
		{"tgz dot-dot", "tgz", []instMember{{name: "../x", kind: 'f', body: "x"}}, "unsafe archive member ../x"},
		{"tgz absolute", "tgz", []instMember{{name: "/x", kind: 'f', body: "x"}}, "unsafe archive member /x"},
		{"tgz link out", "tgz", []instMember{{name: "lnk", kind: 'l', body: "../../../../outside"}}, "unsafe archive member lnk"},
		{"tgz link absolute", "tgz", []instMember{{name: "lnk", kind: 'l', body: "/etc"}}, "unsafe archive member lnk"},
		{"tgz file below link", "tgz", []instMember{{name: "lnk", kind: 'l', body: "."}, {name: "lnk/x", kind: 'f', body: "x"}}, "unsafe archive member lnk"},
		{"tgz link below link", "tgz", []instMember{{name: "a", kind: 'l', body: "."}, {name: "a/b", kind: 'l', body: "."}}, "unsafe archive member a/b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(c.name, "link") {
				t.Skip("symlink cases are POSIX-only")
			}
			parent := instSetup(t)
			srv := instServer(t)
			body := instArchive(t, c.kind, c.members)
			srv.put("/a", http.StatusOK, body)
			instParts = []Part{instPart(c.kind, srv.url("/a"), body)}

			err := Install(context.Background(), instInstallTool(t), io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
			instAssertClean(t, parent)
		})
	}
}

func TestInstallUnpackOptions(t *testing.T) {
	for _, kind := range []string{"zip", "tgz"} {
		t.Run(kind, func(t *testing.T) {
			instSetup(t)
			srv := instServer(t)
			body := instArchive(t, kind, instPkg())
			srv.put("/a", http.StatusOK, body)

			// Strip drops the top directory, Only keeps two members, Into moves them below bin.
			instParts = []Part{{Name: "main", Kind: kind, Source: srv.url("/a"), SHA256: instSum(body), Bytes: int64(len(body)),
				Strip: 1, Only: []string{"pkg/keep.txt", "pkg/tool"}, Into: "bin"}}
			if err := Install(context.Background(), instInstallTool(t), io.Discard); err != nil {
				t.Fatal(err)
			}
			root := Dir("inst-install", "1.0")
			if b, err := os.ReadFile(filepath.Join(root, "bin", "keep.txt")); err != nil || string(b) != "keep" {
				t.Fatalf("bin/keep.txt: %q, %v", b, err)
			}
			for _, gone := range []string{"skip.txt", "nested", "pkg"} {
				if _, err := os.Stat(filepath.Join(root, "bin", gone)); !os.IsNotExist(err) {
					t.Errorf("bin/%s was unpacked but is not in Only or Strip", gone)
				}
			}
			if runtime.GOOS != "windows" {
				fi, err := os.Stat(filepath.Join(root, "bin", "tool"))
				if err != nil || fi.Mode().Perm()&0o111 == 0 {
					t.Errorf("bin/tool lost its executable bit: %v %v", fi, err)
				}
			}
		})
	}
}

func TestInstallStripWithoutOnly(t *testing.T) {
	for _, kind := range []string{"zip", "tgz"} {
		t.Run(kind, func(t *testing.T) {
			instSetup(t)
			srv := instServer(t)
			body := instArchive(t, kind, instPkg())
			srv.put("/a", http.StatusOK, body)
			instParts = []Part{{Name: "main", Kind: kind, Source: srv.url("/a"), SHA256: instSum(body), Bytes: int64(len(body)), Strip: 1}}
			if err := Install(context.Background(), instInstallTool(t), io.Discard); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(Dir("inst-install", "1.0"), "nested", "deep.txt")); err != nil || string(b) != "deep" {
				t.Fatalf("nested/deep.txt: %q, %v", b, err)
			}
		})
	}
}

func TestInstallOnlyMissingIsError(t *testing.T) {
	for _, kind := range []string{"zip", "tgz"} {
		t.Run(kind, func(t *testing.T) {
			parent := instSetup(t)
			srv := instServer(t)
			body := instArchive(t, kind, instPkg())
			srv.put("/a", http.StatusOK, body)
			instParts = []Part{{Name: "main", Kind: kind, Source: srv.url("/a"), SHA256: instSum(body), Bytes: int64(len(body)),
				Only: []string{"pkg/missing"}}}
			err := Install(context.Background(), instInstallTool(t), io.Discard)
			if err == nil || err.Error() != "main: member not in archive: pkg/missing" {
				t.Fatalf("want member not in archive, got %v", err)
			}
			instAssertClean(t, parent)
		})
	}
}

func TestInstallExecBit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are POSIX-only")
	}
	for _, kind := range []string{"zip", "tgz"} {
		t.Run(kind, func(t *testing.T) {
			instSetup(t)
			srv := instServer(t)
			body := instArchive(t, kind, []instMember{{name: "pkg/run", kind: 'f', body: "x", mode: 0o644}})
			srv.put("/a", http.StatusOK, body)
			instParts = []Part{{Name: "main", Kind: kind, Source: srv.url("/a"), SHA256: instSum(body), Bytes: int64(len(body)),
				Strip: 1, Exec: []string{"run"}}}
			if err := Install(context.Background(), instInstallTool(t), io.Discard); err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(filepath.Join(Dir("inst-install", "1.0"), "run"))
			if err != nil || fi.Mode().Perm()&0o111 == 0 {
				t.Fatalf("Exec did not make run executable: %v %v", fi, err)
			}
		})
	}
}

func TestInstallExecMissing(t *testing.T) {
	instSetup(t)
	srv := instServer(t)
	body := instArchive(t, "zip", instPkg())
	srv.put("/a", http.StatusOK, body)
	instParts = []Part{{Name: "main", Kind: "zip", Source: srv.url("/a"), SHA256: instSum(body), Bytes: int64(len(body)),
		Strip: 1, Exec: []string{"nope"}}}
	err := Install(context.Background(), instInstallTool(t), io.Discard)
	if err == nil || err.Error() != "main: exec file missing: nope" {
		t.Fatalf("want exec file missing, got %v", err)
	}
}

func TestInstallSymlinkInsideIsKept(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink cases are POSIX-only")
	}
	instSetup(t)
	srv := instServer(t)
	body := instArchive(t, "tgz", []instMember{
		{name: "pkg/keep.txt", kind: 'f', body: "keep"},
		{name: "pkg/lnk", kind: 'l', body: "keep.txt"},
	})
	srv.put("/a", http.StatusOK, body)
	instParts = []Part{instPart("tgz", srv.url("/a"), body)}
	if err := Install(context.Background(), instInstallTool(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(Dir("inst-install", "1.0"), "pkg", "lnk")); err != nil || string(b) != "keep" {
		t.Fatalf("symlink does not read through: %q, %v", b, err)
	}
}

func TestInstallSecondCallFetchesNothing(t *testing.T) {
	instSetup(t)
	srv := instServer(t)
	body := instArchive(t, "zip", instPkg())
	srv.put("/a", http.StatusOK, body)
	instParts = []Part{instPart("zip", srv.url("/a"), body)}
	tl := instInstallTool(t)

	if err := Install(context.Background(), tl, io.Discard); err != nil {
		t.Fatal(err)
	}
	before := srv.hits.Load()
	if err := Install(context.Background(), tl, io.Discard); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if after := srv.hits.Load(); after != before {
		t.Fatalf("second call fetched %d times", after-before)
	}
}

func TestInstallConcurrentCallsLeaveOneDirectory(t *testing.T) {
	parent := instSetup(t)
	srv := instServer(t)
	body := instArchive(t, "zip", instPkg())
	srv.put("/a", http.StatusOK, body)
	instParts = []Part{instPart("zip", srv.url("/a"), body)}
	tl := instInstallTool(t)

	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { errs <- Install(context.Background(), tl, io.Discard) }()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Errorf("concurrent call: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(Dir("inst-install", "1.0"), "pkg", "keep.txt")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("leftover %s", e.Name())
		}
	}
}

func TestInstallNpmCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake npm is a shell script")
	}
	instSetup(t)
	bin := t.TempDir()
	argsFile := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INST_NPM_ARGS\"\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INST_NPM_ARGS", argsFile)
	instParts = []Part{{Name: "main", Kind: "npm", Source: "inst-pkg@1.2.3", Into: "node"}}

	if err := Install(context.Background(), instInstallTool(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(args) != 6 || args[0] != "install" || args[1] != "--prefix" || args[3] != "--no-fund" ||
		args[4] != "--no-audit" || args[5] != "inst-pkg@1.2.3" {
		t.Fatalf("npm args: %q", args)
	}
	if filepath.Base(args[2]) != "node" || !strings.Contains(args[2], ".tmp-") {
		t.Fatalf("npm prefix is not the part's directory: %s", args[2])
	}
}

func TestLocatedEnvironPathAndKeys(t *testing.T) {
	l := Located{Bin: []string{"/opt/a", "/opt/b"}, Env: []string{"EQ=a=b", "GONE=", "FOO=new"}}
	base := []string{"HOME=/h", "PATH=/usr/bin", "OPT=x=y", "GONE=1", "FOO=old"}
	out := l.Environ(base)
	sep := string(os.PathListSeparator)

	paths := 0
	for _, e := range out {
		if strings.HasPrefix(e, "PATH=") {
			paths++
		}
	}
	if paths != 1 {
		t.Fatalf("want exactly one PATH, got %d in %q", paths, out)
	}
	if want := "PATH=/opt/a" + sep + "/opt/b" + sep + "/usr/bin"; out[1] != want {
		t.Fatalf("PATH = %q, want %q (in place, Bin first)", out[1], want)
	}
	has := func(e string) bool {
		for _, x := range out {
			if x == e {
				return true
			}
		}
		return false
	}
	if !has("OPT=x=y") {
		t.Errorf("a base entry whose value holds = was dropped: %q", out)
	}
	if !has("EQ=a=b") {
		t.Errorf("an Env entry whose value holds = was dropped: %q", out)
	}
	if !has("FOO=new") || has("FOO=old") {
		t.Errorf("Env did not replace FOO: %q", out)
	}
	for _, e := range out {
		if strings.HasPrefix(e, "GONE=") {
			t.Errorf("KEY= did not remove GONE: %q", out)
		}
	}
	if base[1] != "PATH=/usr/bin" {
		t.Errorf("Environ modified base: %q", base)
	}
}

func TestRegisterTwicePanics(t *testing.T) {
	instRegister()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("registering a second tool with one ID did not panic")
		}
		if !strings.Contains(fmt.Sprint(r), "inst-ready") {
			t.Errorf("panic does not name the ID: %v", r)
		}
	}()
	Register(&instTool{id: "inst-ready", version: "1.0"})
}

func TestInfosMeansNeverNull(t *testing.T) {
	instRegister()
	for _, info := range Infos() {
		if info.Means == nil {
			t.Errorf("%s: Means is nil", info.ID)
		}
	}
	b, err := json.Marshal(Infos())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "null") {
		t.Errorf("Infos marshals a null: %s", b)
	}
}

func TestSectionReportsSizeOfMissingTool(t *testing.T) {
	instRegister()
	sec := Section()
	e, ok := sec["inst-fake"].(map[string]any)
	if !ok {
		t.Fatalf("no inst-fake entry: %v", sec)
	}
	if e["ready"] != false || e["why"] != "not installed" ||
		e["install"] != "agent-exec tools install inst-fake" || e["mb"] != 7 {
		t.Fatalf("inst-fake entry: %v", e)
	}
	text := Text(sec)
	if !strings.Contains(text, "inst-fake 1.0 not ready, agent-exec tools install inst-fake (7 MB)") {
		t.Fatalf("Text: %s", text)
	}
}

func TestSectionReadyAndNoBuild(t *testing.T) {
	instRegister()
	sec := Section()
	ready, ok := sec["inst-ready"].(map[string]any)
	if !ok || ready["ready"] != true || ready["why"] != "" || ready["install"] != "" || ready["mb"] != 0 {
		t.Fatalf("inst-ready entry: %v", ready)
	}
	nobuild, ok := sec["inst-nobuild"].(map[string]any)
	if !ok {
		t.Fatalf("no inst-nobuild entry: %v", sec)
	}
	if want := "no build for " + runtime.GOOS + "/" + runtime.GOARCH; nobuild["why"] != want {
		t.Fatalf("inst-nobuild why = %v, want %q", nobuild["why"], want)
	}
}
