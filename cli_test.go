package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// fakeRegistry serves images from memory, and asks for a token like a public registry.
type fakeRegistry struct {
	*httptest.Server
	mu       sync.Mutex        // the client can be another process
	docs     map[string][]byte // manifests by tag or digest, blobs by digest
	login    string            // the Basic header that the token server wants, if any
	refuse   int               // answer every request with this status
	stall    bool              // send half of each layer, then nothing
	location string            // answer every blob with a redirect to this address
	storage  bool              // serve blobs through a redirect to another host name
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	r := &fakeRegistry{docs: map[string][]byte{}}
	r.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if r.refuse != 0 {
			w.WriteHeader(r.refuse)
			return
		}
		if q.URL.Path == "/token" {
			if q.URL.Query().Get("scope") != "repository:team/app:pull" || q.Header.Get("Authorization") != r.login {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"token":"secret"}`)
			return
		}
		if strings.HasPrefix(q.URL.Path, "/storage/") {
			if q.Header.Get("Authorization") != "" { // as S3 and Azure do
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		} else if q.Header.Get("Authorization") != "Bearer secret" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+r.URL+`/token",service="fake"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		id := q.URL.Path[strings.LastIndex(q.URL.Path, "/")+1:]
		r.mu.Lock()
		b, ok := r.docs[id]
		r.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		blob := strings.Contains(q.URL.Path, "/blobs/")
		if blob && r.location != "" {
			w.Header().Set("Location", r.location)
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		if blob && r.storage {
			http.Redirect(w, q, strings.Replace(r.URL, "127.0.0.1", "localhost", 1)+"/storage/"+id, http.StatusTemporaryRedirect)
			return
		}
		if blob && r.stall && b[0] != '{' {
			w.Write(b[:len(b)/2])
			w.(http.Flusher).Flush()
			<-q.Context().Done()
			return
		}
		w.Write(b)
	}))
	r.Start()
	t.Cleanup(r.Close)
	return r
}

func (r *fakeRegistry) put(b []byte) map[string]any {
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(b))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.docs[digest] = b
	return map[string]any{"digest": digest, "size": len(b)}
}

func (r *fakeRegistry) putJSON(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return r.put(b)
}

// image adds an image and gives its entry for an index.
func (r *fakeRegistry) image(platform, config string, layers ...[]byte) map[string]any {
	os, arch, _ := strings.Cut(config, "/")
	list := []any{}
	for _, l := range layers {
		list = append(list, r.put(l))
	}
	d := r.putJSON(map[string]any{
		"config": r.putJSON(map[string]string{"os": os, "architecture": arch}),
		"layers": list,
	})
	p := strings.Split(platform+"//", "/")
	d["platform"] = map[string]string{"os": p[0], "architecture": p[1], "variant": p[2]}
	return d
}

func (r *fakeRegistry) index(entries ...map[string]any) {
	digest := r.putJSON(map[string]any{"manifests": entries})["digest"].(string)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.docs["latest"] = r.docs[digest]
}

func (r *fakeRegistry) run(args ...string) (int, string, string) {
	var out, errs bytes.Buffer
	code := run(append(args, strings.TrimPrefix(r.URL, "http://")+"/team/app"), &out, &errs)
	return code, out.String(), errs.String()
}

func zip(b []byte) []byte {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	w.Write(b)
	w.Close()
	return z.Bytes()
}

func expect(t *testing.T, r *fakeRegistry, code int, want string, args ...string) string {
	t.Helper()
	got, out, errs := r.run(args...)
	if got != code || !strings.Contains(out+errs, want) {
		t.Errorf("%v: exit %d, want %d with %q in\n%s%s", args, got, code, want, out, errs)
	}
	return out
}

func TestWrongProgramInOnePlatform(t *testing.T) {
	r := newFakeRegistry(t)
	base := zip(tarball(t, reg("bin/sh", arm64)))
	r.index(
		r.image("linux/amd64", "linux/amd64", zip(tarball(t, reg("bin/sh", amd64), reg("lib/old.so", elf(62, 3))))),
		r.image("linux/arm64/v8", "linux/arm64", base, zip(tarball(t, reg("app/tool", amd64)))),
		r.image("windows/amd64", "windows/amd64"),
		r.image("unknown/unknown", "unknown/unknown"),
	)
	out := expect(t, r, exitFound, "1 of 2 checked platforms wrong, 2 not for Linux and skipped")
	for _, line := range []string{
		"ok      linux/amd64     2 programs\n",
		"WRONG   linux/arm64/v8  1 of 2 programs built for something else\n",
		"        amd64    /app/tool (layer 2 of 2)\n",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("no %q in\n%s", line, out)
		}
	}
	expect(t, r, exitClean, "0 of 1 checked platforms wrong", "--platform", "linux/amd64")
	expect(t, r, exitFound, "1 of 1 checked platforms wrong", "--platform", "linux/arm64")
	expect(t, r, exitError, "the image has no platform linux/riscv64", "--platform", "linux/arm64", "--platform", "linux/riscv64")
	expect(t, r, exitError, "no Linux platform", "--platform", "windows/amd64")
	expect(t, r, exitClean, "1 ignored", "--ignore", "/app")
	expect(t, r, exitClean, "1 ignored", "--ignore", "/*/tool")
	expect(t, r, exitFound, "/app/tool", "--ignore", "/ap")

	var parsed report
	if err := json.Unmarshal([]byte(expect(t, r, exitFound, "", "--json")), &parsed); err != nil {
		t.Fatal(err)
	}
	if p := parsed.Platforms[1]; p.Status != "wrong" || p.Wrong[0] != (finding{"/app/tool", "amd64", 2}) {
		t.Errorf("JSON: %+v", p)
	}
}

func TestFilesNobodyCanStartAreOnlyMentioned(t *testing.T) {
	lib := reg("app/linux-x64/a.node", amd64)
	lib.Mode = 0o644
	r := newFakeRegistry(t)
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/a", arm64), lib)))
	out := expect(t, r, exitClean, "not counted: 1 foreign file without execute permission")
	if !strings.Contains(out, "arm64     1 program\n") {
		t.Errorf("%s", out)
	}
	expect(t, r, exitFound, "1 of 2 programs", "--all")
	expect(t, r, exitClean, "1 ignored", "--all", "--ignore", "/app/linux-*")

	// Execute permission for the owner only is enough.
	lib.Mode = 0o700
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, lib, hard("b", lib.Name))))
	expect(t, r, exitFound, "2 of 2 programs")
}

func TestCompressionIsRecognisedByContent(t *testing.T) {
	plain := tarball(t, reg("bin/a", amd64))
	enc, _ := zstd.NewWriter(nil)
	for name, layer := range map[string][]byte{"tar": plain, "gzip": zip(plain), "zstd": enc.EncodeAll(plain, nil)} {
		t.Run(name, func(t *testing.T) {
			r := newFakeRegistry(t)
			r.index(r.image("linux/arm64", "linux/arm64", layer))
			expect(t, r, exitFound, "amd64    /bin/a")
		})
	}
}

func TestImageWithoutIndex(t *testing.T) {
	r := newFakeRegistry(t)
	d := r.image("", "linux/arm64", tarball(t, reg("bin/a", amd64)))
	r.docs["latest"] = r.docs[d["digest"].(string)]
	expect(t, r, exitFound, "WRONG   linux/arm64")
	expect(t, r, exitError, "no platform linux/amd64", "--platform", "linux/amd64")

	// An index entry that names no platform must not be skipped.
	delete(d, "platform")
	r.index(d)
	expect(t, r, exitFound, "WRONG   linux/arm64")
}

func TestUnclearPlatformIsNeverSkipped(t *testing.T) {
	good := tarball(t, reg("bin/a", amd64))
	run := func(platform map[string]string, config string) *fakeRegistry {
		r := newFakeRegistry(t)
		odd := r.image("x/x", config, tarball(t, reg("bin/odd", amd64)))
		odd["platform"] = platform
		r.index(r.image("linux/amd64", "linux/amd64", good), odd)
		return r
	}
	// Not named in the index: the image itself says what it is.
	expect(t, run(map[string]string{}, "linux/arm64"), exitFound, "WRONG   linux/arm64")
	expect(t, run(map[string]string{"architecture": "arm64"}, "linux/arm64"), exitFound, "WRONG   linux/arm64")
	expect(t, run(map[string]string{"os": "linux"}, "linux/arm64"), exitFound, "WRONG   linux/arm64")
	// Named in a way that nobody knows, or nowhere.
	expect(t, run(map[string]string{"os": "Linux", "architecture": "arm64"}, "linux/arm64"), exitError, "unknown operating system")
	expect(t, run(map[string]string{"os": "unknown", "architecture": "arm64"}, "linux/arm64"), exitError, "unknown operating system")
	expect(t, run(map[string]string{}, "/"), exitError, "neither the index nor the image names a platform")
	// Known, and not for Linux.
	expect(t, run(map[string]string{"os": "windows", "architecture": "amd64"}, "windows/amd64"), exitClean, "1 not for Linux and skipped")
}

func TestMacProgramInLinuxImage(t *testing.T) {
	thin := "\xcf\xfa\xed\xfe\x0c\x00\x00\x01\x00\x00\x00\x00\x02\x00\x00\x00" + strings.Repeat("\x00", 16)
	fatHeader := "\xca\xfe\xba\xbe\x00\x00\x00\x02" + strings.Repeat("\x00", 10) + "\x10\x00" // first part at 4096
	fatHeader += strings.Repeat("\x00", 4096-len(fatHeader))
	fat := fatHeader + thin
	r := newFakeRegistry(t)
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/thin", thin), reg("bin/fat", fat))))
	out := expect(t, r, exitFound, "2 of 2 programs")
	if !strings.Contains(out, "macOS    /bin/thin") || !strings.Contains(out, "macOS    /bin/fat") {
		t.Error(out)
	}
	java := "\xca\xfe\xba\xbe\x00\x00\x00\x34" + strings.Repeat("\x00", 24)
	library := strings.Replace(thin, "\x02", "\x06", 1)
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("a.class", java), reg("a.dylib", library),
		reg("a.node", fatHeader+library), reg("cut.node", fatHeader[:100]))))
	expect(t, r, exitClean, "no programs found, so nothing was compared")
}

func TestRedirectsKeepSecrets(t *testing.T) {
	seen := "no request"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { seen = q.Header.Get("Authorization") }))
	defer other.Close()
	for _, to := range []string{other.URL + "/x", "http://127.0.0.1:1/x?Signature=TOPSECRET", "http://[bad/x?Signature=TOPSECRET", "%zz?Signature=TOPSECRET"} {
		r := newFakeRegistry(t)
		r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/a", arm64))))
		r.location = to
		out := expect(t, r, exitError, "ERROR")
		if strings.Contains(out, "TOPSECRET") {
			t.Errorf("the signature is in the output: %s", out)
		}
	}
	if seen != "" {
		t.Errorf("another port was sent %q", seen)
	}
}

func TestIndexAndConfigDisagree(t *testing.T) {
	r := newFakeRegistry(t)
	r.index(r.image("linux/arm64", "linux/amd64", tarball(t, reg("bin/a", arm64))))
	expect(t, r, exitFound, "the index says linux/arm64, the image itself says linux/amd64")
}

func Test32BitX86RunsOnAmd64ButArmDoesNotOnArm64(t *testing.T) {
	small := func(machine byte) string {
		return "\x7fELF\x01\x01\x01" + strings.Repeat("\x00", 9) + "\x02\x00" + string(machine) + "\x00"
	}
	r := newFakeRegistry(t)
	r.index(r.image("linux/amd64", "linux/amd64", tarball(t, reg("bin/a", small(3)))))
	expect(t, r, exitClean, "1 program")
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/a", small(40)))))
	expect(t, r, exitFound, "arm      /bin/a")
}

func TestPrivateRegistryAndStorageRedirect(t *testing.T) {
	r := newFakeRegistry(t)
	r.storage = true
	r.login = "Basic bWU6cHc=" // me:pw
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/a", arm64))))
	expect(t, r, exitError, "login at")
	t.Setenv("PLATFORMPROOF_USERNAME", "me")
	t.Setenv("PLATFORMPROOF_PASSWORD", "pw")
	expect(t, r, exitClean, "1 program")
}

// Nothing that could not be read in full may look like a clean image, or like a finding.
func TestBrokenImagesAreErrors(t *testing.T) {
	good := zip(tarball(t, reg("bin/a", arm64)))
	bomb := func(e ...entry) func(*fakeRegistry) {
		return func(r *fakeRegistry) { r.index(r.image("linux/arm64", "linux/arm64", tarball(t, e...))) }
	}
	for name, c := range map[string]struct {
		build func(*fakeRegistry)
		want  string
		args  []string
	}{
		"missing image":     {func(r *fakeRegistry) {}, "was not found", nil},
		"too many requests": {func(r *fakeRegistry) { r.refuse = 429 }, "too many requests", nil},
		"not an image":      {func(r *fakeRegistry) { r.docs["latest"] = []byte(`{}`) }, "not a container image", nil},
		"not JSON":          {func(r *fakeRegistry) { r.docs["latest"] = []byte("<html>") }, "invalid character", nil},
		"huge manifest":     {func(r *fakeRegistry) { r.docs["latest"] = bytes.Repeat([]byte(" "), maxJSON+1) }, "larger than", nil},
		"empty index":       {func(r *fakeRegistry) { r.docs["latest"] = []byte(`{"manifests":[]}`) }, "no Linux platform", nil},
		"changed layer": {func(r *fakeRegistry) {
			r.index(r.image("linux/arm64", "linux/arm64", good))
			r.docs[r.put(good)["digest"].(string)] = zip(tarball(t, reg("bin/a", amd64)))
		}, "does not match its digest", nil},
		"changed manifest": {func(r *fakeRegistry) {
			d := r.image("linux/arm64", "linux/arm64", good)
			r.index(d)
			r.docs[d["digest"].(string)] = append(r.docs[d["digest"].(string)], ' ')
		}, "does not match its digest", nil},
		"layer cut short": {func(r *fakeRegistry) { r.index(r.image("linux/arm64", "linux/arm64", good[:len(good)/2])) }, "unexpected EOF", nil},
		"archive cut short": {func(r *fakeRegistry) {
			r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/a", arm64+strings.Repeat("x", 4000)))[:2000]))
		}, "unexpected EOF", nil},
		"layer is not an archive": {func(r *fakeRegistry) { r.index(r.image("linux/arm64", "linux/arm64", bytes.Repeat([]byte("x"), 2000))) }, "invalid tar header", nil},
		"longer than announced": {func(r *fakeRegistry) {
			l := r.put(good)
			l["size"] = 10
			d := r.putJSON(map[string]any{"config": r.putJSON(map[string]string{"os": "linux", "architecture": "arm64"}), "layers": []any{l}})
			r.docs["latest"] = r.docs[d["digest"].(string)]
		}, "more data than announced", nil},
		"bad digest": {func(r *fakeRegistry) {
			r.index(map[string]any{"digest": "sha256:../../x", "platform": map[string]string{"os": "linux", "architecture": "arm64"}})
		}, "not a sha256 digest", nil},
		"large download": {func(r *fakeRegistry) {
			r.index(r.image("linux/arm64", "linux/arm64", make([]byte, 600_000), make([]byte, 600_001)))
		}, "larger than 1 MB", []string{"--max-download", "1"}},
		"unknown architecture": {func(r *fakeRegistry) { r.index(r.image("linux/vax", "linux/vax", good)) }, `programs for "vax"`, nil},
		"file inside a file":   {bomb(reg("a", "x"), reg("a/b", "x")), "not a directory", nil},
		"loop of links":        {bomb(sym("a", "b"), sym("b", "a"), reg("a/c", "x")), "too many symbolic links", nil},
		"unknown entry type":   {bomb(entry{tar.Header{Name: "a", Typeflag: 'Z'}, ""}), "unknown entry type", nil},
		"link to nothing":      {bomb(hard("a", "b")), "not a file in the image", nil},
		"very long path":       {bomb(reg(strings.Repeat("a/", 3000)+"b", "x")), "longer than 4096", nil},
		"very deep tree":       {bomb(dir(strings.Repeat("a/", 1500)), sym("s", strings.Repeat("a/", 1500)), reg("s/"+strings.Repeat("a/", 1500)+"b", "x")), "nested more than", nil},
		"time is up": {func(r *fakeRegistry) {
			r.stall = true
			r.index(r.image("linux/arm64", "linux/arm64", good))
		}, "deadline exceeded", []string{"--timeout", "300ms"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFakeRegistry(t)
			c.build(r)
			expect(t, r, exitError, c.want, c.args...)
		})
	}
}

// A finding on one platform does not hide that another could not be checked.
func TestIncompleteCheckIsNotAFinding(t *testing.T) {
	r := newFakeRegistry(t)
	bad := r.image("linux/arm64", "linux/arm64", []byte("junk, not a tar archive"))
	r.index(r.image("linux/amd64", "linux/amd64", tarball(t, reg("bin/a", arm64))), bad)
	out := expect(t, r, exitError, "1 of 1 checked platforms wrong, 1 could not be checked")
	if !strings.Contains(out, "/bin/a") {
		t.Errorf("the finding is missing in\n%s", out)
	}
}

func TestLimitsOnUnpackedDataAndFiles(t *testing.T) {
	left := int64(1000)
	c := &counter{r: strings.NewReader(strings.Repeat("x", 1000)), left: left, ctx: t.Context()}
	if _, err := io.Copy(io.Discard, c); !errors.Is(err, errTooLong) {
		t.Errorf("bytes: %v", err)
	}
	r := newRootfs()
	r.nodes = maxNodes - 1
	if err := r.apply(bytes.NewReader(tarball(t, reg("a", "")))); err != nil {
		t.Error(err)
	}
	if err := r.apply(bytes.NewReader(tarball(t, reg("b", "")))); err == nil {
		t.Error("no limit on files")
	}
	r = newRootfs()
	r.names = maxNames - 2
	if err := r.apply(bytes.NewReader(tarball(t, reg("abc", "")))); err == nil {
		t.Error("no limit on the length of all names")
	}
}

func TestHostileNamesCannotForgeOutput(t *testing.T) {
	r := newFakeRegistry(t)
	evil := "bin/\x1b[2J\x1b]0;x\a\nok      linux/arm64     1 program\u202e\u009b31m\U0001f600"
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg(evil, amd64))))
	for _, args := range [][]string{nil, {"--json"}} {
		out := expect(t, r, exitFound, "", args...)
		if strings.ContainsAny(out, "\x1b\a\u202e\u009b") || strings.Contains(out, "\nok ") {
			t.Errorf("%v: %q", args, out)
		}
		if args == nil {
			continue
		}
		var parsed report
		if err := json.Unmarshal([]byte(out), &parsed); err != nil || parsed.Platforms[0].Wrong[0].Path != "/"+evil {
			t.Errorf("the JSON does not give the path back: %v\n%s", err, out)
		}
	}
	r.index(r.image("linux/\x1b[31m", "linux/x", nil))
	if out := expect(t, r, exitError, "ERROR"); strings.Contains(out, "\x1b") {
		t.Errorf("%q", out)
	}
}

func TestLimitOnReportedPaths(t *testing.T) {
	r := newFakeRegistry(t)
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/a", amd64))))
	im, err := parseImage(strings.TrimPrefix(r.URL, "http://") + "/team/app")
	if err != nil {
		t.Fatal(err)
	}
	full := maxReported
	rep, err := check(t.Context(), newRegistry(im, "", ""), "", options{matched: map[string]bool{}, reported: &full, maxDownload: 1e6}, func(string) {})
	if err != nil || rep.exitCode() != exitError || !strings.Contains(rep.text(), "too many wrong programs") {
		t.Errorf("no limit on findings: %v, %v", rep, err)
	}
}

func TestParseImage(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for in, want := range map[string]image{
		"redis":                         {"registry-1.docker.io", "library/redis", "latest"},
		"redis:8":                       {"registry-1.docker.io", "library/redis", "8"},
		"docker.io/redis":               {"registry-1.docker.io", "library/redis", "latest"},
		"grafana/loki:3":                {"registry-1.docker.io", "grafana/loki", "3"},
		"ghcr.io/a/b/c@" + digest:       {"ghcr.io", "a/b/c", digest},
		"ghcr.io/a/b:v1@" + digest:      {"ghcr.io", "a/b", digest},
		"localhost/app":                 {"localhost", "app", "latest"},
		"registry.example.com:5000/a:b": {"registry.example.com:5000", "a", "b"},
	} {
		if got, err := parseImage(in); err != nil || got != want {
			t.Errorf("%s: %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "Redis", "a b", "a/../b", "-x/y:", "a@sha256:12", "ghcr.io/", "evil.com?x/y", "u@host.com/a", "a:b:c"} {
		if got, err := parseImage(in); err == nil {
			t.Errorf("%q was accepted as %v", in, got)
		}
	}
}

func TestPlainHTTPOnlyOnThisComputer(t *testing.T) {
	for host, want := range map[string]string{"localhost:5000": "http", "127.0.0.1:5000": "http", "[::1]:5000": "http", "10.0.0.1:5000": "https", "localhost.evil.com": "https"} {
		if got := newRegistry(image{host: host}, "", "").scheme; got != want {
			t.Errorf("%s: %s", host, got)
		}
	}
}

// The exit codes that a shell sees, from a real process.
func TestMain(m *testing.M) {
	if os.Getenv("PLATFORMPROOF_TEST_CRASH") != "" {
		var none *registry
		check(nil, none, "", options{}, nil) //nolint:staticcheck // the crash is the point
	}
	if args := os.Getenv("PLATFORMPROOF_TEST_ARGS"); args != "" {
		os.Args = append(os.Args[:1], strings.Fields(args)...)
		main()
	}
	os.Exit(m.Run())
}

func TestExitCodesOfTheProcess(t *testing.T) {
	r := newFakeRegistry(t)
	r.index(r.image("linux/arm64", "linux/arm64", tarball(t, reg("bin/a", amd64))))
	name := strings.TrimPrefix(r.URL, "http://") + "/team/app"
	for env, want := range map[string]int{
		"ARGS=--version":                   exitClean,
		"ARGS=--help":                      exitClean,
		"ARGS=" + name:                     exitFound,
		"ARGS=" + name + " --json":         exitFound,
		"ARGS=" + name + " --ignore /bin":  exitClean,
		"ARGS=" + name + " --nonsense":     exitError,
		"ARGS=" + name + " second":         exitError,
		"ARGS=" + name + " --ignore bin":   exitError,
		"ARGS=" + name + " --platform arm": exitError,
		"CRASH=1":                          exitError,
	} {
		cmd := exec.CommandContext(t.Context(), os.Args[0])
		cmd.WaitDelay = time.Second
		cmd.Env = append(os.Environ(), "PLATFORMPROOF_TEST_"+env)
		out, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); got != want {
			t.Errorf("%s: exit %d, want %d\n%s", env, got, want, out)
		}
	}

	// A full disk or closed output must not look like a result.
	cmd := exec.CommandContext(t.Context(), os.Args[0])
	cmd.Env = append(os.Environ(), "PLATFORMPROOF_TEST_ARGS="+name)
	readOnly, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	cmd.Stdout = readOnly
	if err := cmd.Run(); cmd.ProcessState.ExitCode() != exitError {
		t.Errorf("unwritable output: %v", err)
	}
}
