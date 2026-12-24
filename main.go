// Command platformproof checks that the programs inside a container image are built for the
// platform the image claims.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const version = "0.1.0"

const (
	exitClean = 0
	exitFound = 1
	exitError = 2 // also what the Go runtime uses for a crash
)

const usage = `Usage: platformproof [options] IMAGE

Checks that every program inside a container image is built for the platform the image claims.
IMAGE is a name in a registry, such as redis:8 or ghcr.io/owner/app@sha256:...

  --platform OS/ARCH[/VARIANT]  check only this platform; can be repeated (default: every Linux platform)
  --ignore PATH                 accept foreign programs at this path or below it; can be repeated,
                                * ? [] match within one path part
  --all                         also count foreign libraries and other files that lack execute permission
  --json                        print JSON
  --max-download MB             refuse a platform with larger compressed layers (default 4096)
  --timeout DURATION            stop after this long (default 30m)
  --version                     print the version

PLATFORMPROOF_USERNAME and PLATFORMPROOF_PASSWORD log in to a private registry.

Exit code: 0 nothing wrong found, 1 wrong programs found, 2 the check could not be completed.
`

type finding struct {
	Path  string `json:"path"`
	Arch  string `json:"arch"`
	Layer int    `json:"layer"`
}

type platformReport struct {
	Platform       string    `json:"platform"`
	Digest         string    `json:"digest"`
	Status         string    `json:"status"` // ok, wrong, skipped or error
	Error          string    `json:"error,omitempty"`
	ConfigPlatform string    `json:"config_platform,omitempty"` // only if it contradicts the index
	Layers         int       `json:"layers"`
	Programs       int       `json:"programs"`
	Ignored        int       `json:"ignored"`
	Wrong          []finding `json:"wrong"`
	NotExecutable  []finding `json:"not_executable"` // foreign too, but without execute permission
}

type report struct {
	Image     string           `json:"image"`
	Digest    string           `json:"digest"`
	Platforms []platformReport `json:"platforms"`
}

type options struct {
	platforms, ignore list
	matched           map[string]bool // the entries of platforms that the image has
	maxDownload       int64
	reported          *int // bytes in the paths of all findings so far
	all               bool // count files without execute permission too
}

type list []string

func (l *list) String() string     { return strings.Join(*l, " ") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "platformproof: %s\n", clean(err.Error()))
		return exitError
	}
	o := options{matched: map[string]bool{}, reported: new(int)}
	f := flag.NewFlagSet("platformproof", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.Var(&o.platforms, "platform", "")
	f.Var(&o.ignore, "ignore", "")
	f.BoolVar(&o.all, "all", false, "")
	asJSON := f.Bool("json", false, "")
	megabytes := f.Int64("max-download", 4096, "")
	timeout := f.Duration("timeout", 30*time.Minute, "")
	showVersion := f.Bool("version", false, "")
	var names []string
	for rest := args; ; { // options may follow the image name
		if err := f.Parse(rest); errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return exitClean
		} else if err != nil {
			return fail(fmt.Errorf("%w (see --help)", err))
		}
		if f.NArg() == 0 {
			break
		}
		names, rest = append(names, f.Arg(0)), f.Args()[1:]
	}
	if *showVersion {
		fmt.Fprintln(stdout, "platformproof", version)
		return exitClean
	}
	if len(names) != 1 {
		return fail(errors.New("give one image name (see --help)"))
	}
	if *megabytes < 1 || *megabytes > 1<<20 {
		return fail(errors.New("--max-download must be between 1 and 1048576"))
	}
	o.maxDownload = *megabytes * 1e6
	for _, p := range o.platforms {
		if n := strings.Count(p, "/"); n < 1 || n > 2 {
			return fail(fmt.Errorf("--platform %q must look like linux/arm64", p))
		}
	}
	for _, p := range o.ignore {
		if _, err := path.Match(p, ""); err != nil || !strings.HasPrefix(p, "/") {
			return fail(fmt.Errorf("--ignore %q must be a path that starts with /", p))
		}
	}
	im, err := parseImage(names[0])
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	reg := newRegistry(im, os.Getenv("PLATFORMPROOF_USERNAME"), os.Getenv("PLATFORMPROOF_PASSWORD"))
	rep, err := check(ctx, reg, names[0], o, func(s string) { fmt.Fprintln(stderr, clean(s)) })
	if err != nil {
		return fail(err)
	}
	text := rep.text()
	if *asJSON {
		if text, err = rep.json(); err != nil {
			return fail(err)
		}
	}
	if _, err := io.WriteString(stdout, text); err != nil {
		return fail(err)
	}
	return rep.exitCode()
}

func check(ctx context.Context, reg *registry, name string, o options, progress func(string)) (report, error) {
	rep := report{Image: name}
	var top manifest
	want := ""
	if digestRE.MatchString(reg.ref) {
		want = reg.ref
	}
	var err error
	if rep.Digest, err = reg.document(ctx, "manifests/"+reg.ref, want, &top); err != nil {
		return rep, err
	}

	if top.Manifests == nil {
		if top.Config == nil {
			return rep, errors.New("this is not a container image in a supported format")
		}
		top.Manifests = []descriptor{{Digest: rep.Digest}} // an image without an index
	}
	checked := 0
	for _, d := range top.Manifests {
		p := platformReport{Digest: d.Digest, Wrong: []finding{}, NotExecutable: []finding{}}
		// With half a platform or none, the image itself has to say what it is.
		if d.Platform != nil && d.Platform.OS != "" && d.Platform.Architecture != "" {
			p.Platform = platformName(d.Platform.OS, d.Platform.Architecture, d.Platform.Variant)
		}
		if p.Platform == "" || o.wants(p.Platform) {
			if err := checkPlatform(ctx, reg, &p, o, progress); err != nil {
				p.Status, p.Error = "error", err.Error()
			}
		}
		if p.Status == "" {
			continue // not asked for
		}
		if p.Status != "skipped" {
			checked++
		}
		rep.Platforms = append(rep.Platforms, p)
	}
	for _, asked := range o.platforms {
		if !o.matched[asked] && rep.exitCode() != exitError {
			return rep, fmt.Errorf("the image has no platform %s", asked)
		}
	}
	if checked == 0 {
		return rep, errors.New("the image has no Linux platform to check")
	}
	return rep, nil
}

func platformName(os, arch, variant string) string {
	if variant != "" {
		arch += "/" + variant
	}
	return os + "/" + arch
}

// wants tells whether a platform was asked for. linux/arm asks for every variant of it.
func (o options) wants(name string) bool {
	found := len(o.platforms) == 0
	for _, a := range o.platforms {
		if name == a || strings.HasPrefix(name, a+"/") {
			found, o.matched[a] = true, true
		}
	}
	return found
}

// skip passes over a platform only if it is certain that it is not for Linux.
func skip(p *platformReport) error {
	os, _, _ := strings.Cut(p.Platform, "/")
	switch os {
	case "windows", "darwin", "freebsd", "netbsd", "openbsd", "dragonfly", "solaris", "illumos", "aix", "plan9", "android", "ios", "js", "wasi", "wasip1":
	default:
		if p.Platform != "unknown/unknown" { // build attestations, which are not images
			return fmt.Errorf("unknown operating system %q", os)
		}
	}
	p.Status = "skipped"
	return nil
}

// checkPlatform fills in p. It leaves the status empty if the platform turns out not to be asked for.
func checkPlatform(ctx context.Context, reg *registry, p *platformReport, o options, progress func(string)) error {
	if p.Platform != "" && !strings.HasPrefix(p.Platform, "linux/") {
		return skip(p)
	}
	if !digestRE.MatchString(p.Digest) {
		return fmt.Errorf("%q is not a sha256 digest", p.Digest)
	}
	var m manifest
	if _, err := reg.document(ctx, "manifests/"+p.Digest, p.Digest, &m); err != nil {
		return err
	}
	if m.Config == nil {
		return errors.New("this platform has no image manifest")
	}
	var size int64
	for _, d := range append([]descriptor{*m.Config}, m.Layers...) {
		if !digestRE.MatchString(d.Digest) || d.Size < 0 {
			return fmt.Errorf("bad digest or size in the manifest: %q", d.Digest)
		}
		if size += d.Size; d.Size > o.maxDownload || size > o.maxDownload {
			return fmt.Errorf("the layers are larger than %d MB (see --max-download)", o.maxDownload/1e6)
		}
	}
	var config struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Variant      string `json:"variant"`
	}
	if _, err := reg.document(ctx, "blobs/"+m.Config.Digest, m.Config.Digest, &config); err != nil {
		return err
	}
	inConfig := platformName(config.OS, config.Architecture, config.Variant)
	if p.Platform == "" {
		if config.OS == "" || config.Architecture == "" {
			return errors.New("neither the index nor the image names a platform")
		}
		if p.Platform = inConfig; !o.wants(inConfig) {
			return nil
		}
	}
	part := strings.Split(p.Platform, "/")
	if part[0] != "linux" {
		return skip(p)
	}
	want := part[1]
	if !known(want) {
		return fmt.Errorf("programs for %q cannot be recognised", want)
	}
	if config.OS != part[0] || config.Architecture != want {
		p.ConfigPlatform = inConfig
	}

	progress(fmt.Sprintf("reading %s: %d layers, %.1f MB", p.Platform, len(m.Layers), float64(size)/1e6))
	fs, unpacked := newRootfs(), int64(maxUnpacked)
	for _, d := range m.Layers {
		if err := reg.layer(ctx, d, fs, &unpacked); err != nil {
			return err
		}
	}
	p.Layers = len(m.Layers)
	programs, err := fs.programs(ctx)
	if err != nil {
		return err
	}
	for _, f := range programs {
		counts := f.runnable || o.all
		if counts {
			p.Programs++
		}
		// 64-bit x86 kernels run 32-bit x86 programs.
		if f.arch == want || want == "amd64" && f.arch == "386" {
			continue
		}
		if ignored(f.path, o.ignore) {
			p.Ignored++
			continue
		}
		if *o.reported += len(f.path); *o.reported > maxReported {
			return fmt.Errorf("too many wrong programs: their paths take more than %d MB", maxReported>>20)
		}
		if counts {
			p.Wrong = append(p.Wrong, finding{f.path, f.arch, f.layer})
		} else {
			p.NotExecutable = append(p.NotExecutable, finding{f.path, f.arch, f.layer})
		}
	}
	p.Status = "ok"
	if len(p.Wrong) > 0 || p.ConfigPlatform != "" {
		p.Status = "wrong"
	}
	return nil
}

// ignored tells whether a pattern matches the path or a directory above it.
func ignored(p string, patterns []string) bool {
	for ; p != "/"; p = path.Dir(p) {
		for _, pattern := range patterns {
			if ok, _ := path.Match(strings.TrimRight(pattern, "/"), p); ok {
				return true
			}
		}
	}
	return false
}

func (r report) exitCode() int {
	code := exitClean
	for _, p := range r.Platforms {
		switch p.Status {
		case "wrong":
			code = max(code, exitFound)
		case "error":
			code = exitError
		}
	}
	return code
}

const maxShown = 10

const maxReported = 16 << 20 // bytes in the paths of all findings, which JSON writes several times larger

func (r report) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n%s\n\n", clean(r.Image), r.Digest)
	wrong, failed, checked, skipped := 0, 0, 0, 0
	for _, p := range r.Platforms {
		line := func(status, format string, args ...any) {
			fmt.Fprintf(&b, "%-7s %-15s %s\n", status, clean(p.Platform), clean(fmt.Sprintf(format, args...)))
		}
		switch p.Status {
		case "skipped":
			skipped++
			continue
		case "error":
			failed++
			line("ERROR", "%s", p.Error)
			continue
		}
		checked++
		note := ""
		if p.Ignored > 0 {
			note = fmt.Sprintf(", %d ignored", p.Ignored)
		}
		if p.Status == "ok" && p.Programs == 0 {
			line("ok", "no programs found, so nothing was compared%s", note)
		} else if p.Status == "ok" {
			line("ok", "%s%s", count(p.Programs, "program"), note)
		} else {
			wrong++
			line("WRONG", "%d of %s built for something else%s", len(p.Wrong), count(p.Programs, "program"), note)
		}
		if p.ConfigPlatform != "" {
			fmt.Fprintf(&b, "        the index says %s, the image itself says %s\n", clean(p.Platform), clean(p.ConfigPlatform))
		}
		for i, f := range p.Wrong {
			if i == maxShown {
				fmt.Fprintf(&b, "        ... and %d more, all listed with --json\n", len(p.Wrong)-i)
				break
			}
			fmt.Fprintf(&b, "        %-8s %s (layer %d of %d)\n", f.Arch, clean(f.Path), f.Layer, p.Layers)
		}
		if n := len(p.NotExecutable); n > 0 {
			fmt.Fprintf(&b, "        not counted: %s without execute permission, such as libraries (see --all)\n", count(n, "foreign file"))
		}
	}
	fmt.Fprintf(&b, "\n%d of %d checked platforms wrong", wrong, checked)
	if failed > 0 {
		fmt.Fprintf(&b, ", %d could not be checked", failed)
	}
	if skipped > 0 {
		fmt.Fprintf(&b, ", %d not for Linux and skipped", skipped)
	}
	b.WriteString("\n")
	return b.String()
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// json gives plain ASCII, so that a hostile path cannot reach the terminal this way either.
func (r report) json() (string, error) {
	raw, err := json.MarshalIndent(r, "", "  ")
	var b strings.Builder
	for _, c := range string(raw) {
		switch {
		case c < 0x7f:
			b.WriteRune(c)
		case c < 0x10000:
			fmt.Fprintf(&b, "\\u%04x", c)
		default:
			c -= 0x10000
			fmt.Fprintf(&b, "\\u%04x\\u%04x", 0xd800+c>>10, 0xdc00+c&0x3ff)
		}
	}
	return b.String() + "\n", err
}

// clean quotes text from an image or a registry that could move the cursor, change colours,
// reorder letters or fake a second line.
func clean(s string) string {
	if utf8.ValidString(s) && strings.IndexFunc(s, func(c rune) bool { return !unicode.IsPrint(c) }) < 0 {
		return s
	}
	return strconv.Quote(s)
}
